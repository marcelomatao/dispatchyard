package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"golang.org/x/oauth2"
)

// clockSkew is how far the provider's clock may be from the broker's when
// a fresh sign-in's auth_time is checked.
const clockSkew = time.Minute

// The messages of a refused sign-in.
const (
	msgUsed     = "This sign-in link is not valid or was already used. Sign in again."
	msgRefused  = "The sign-in provider did not sign you in."
	msgNotFresh = "The sign-in provider did not ask you to sign in again."
	msgNoAnswer = "The sign-in provider did not answer as expected. Try again later."
)

// errorCode is the form of an OAuth error code worth logging; anything else
// the provider sends is not logged.
var errorCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// claims are the ID token claims the broker keeps, beyond the ones go-oidc
// checks.
type claims struct {
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Groups        []string        `json:"groups"`
	AuthTime      float64         `json:"auth_time"`
	AuthorizedBy  string          `json:"azp"`
}

// handleCallback finishes a sign-in: it opens the Login sealed in the login
// cookie, checks the state, trades the code and PKCE verifier for tokens,
// checks the ID token and its nonce, and starts a new session. A callback
// works once because the provider takes a code once: a used code comes
// back as invalid_grant. Tokens are dropped once checked; none is stored
// or logged.
func (a *Auth) handleCallback(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ctx := r.Context()
	setCookie(w, loginCookie, "", -1)
	c, err := r.Cookie(loginCookie)
	if err != nil {
		a.refuse(w, r, http.StatusBadRequest, msgUsed, "no login cookie")
		return
	}
	l, err := a.logins.open(c.Value, a.now())
	if err != nil {
		a.refuse(w, r, http.StatusBadRequest, msgUsed, "no sign-in under way for the login cookie")
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(l.State)) != 1 {
		a.refuse(w, r, http.StatusBadRequest, msgUsed, "the state does not match")
		return
	}
	if code := q.Get("error"); code != "" {
		if !errorCode.MatchString(code) {
			code = "unreadable"
		}
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the provider refused", "error", code)
		return
	}
	if q.Get("code") == "" {
		a.refuse(w, r, http.StatusBadRequest, msgUsed, "no code")
		return
	}

	// oauth2 calls the provider with the client the context carries.
	exchangeCtx := context.WithValue(ctx, oauth2.HTTPClient, a.client)
	tok, err := a.oauth.Exchange(exchangeCtx, q.Get("code"), oauth2.VerifierOption(l.Verifier))
	received := a.now()
	if err != nil {
		var re *oauth2.RetrieveError
		code := "none"
		if errors.As(err, &re) && errorCode.MatchString(re.ErrorCode) {
			code = re.ErrorCode
		}
		if code == "invalid_grant" {
			a.refuse(w, r, http.StatusBadRequest, msgUsed, "the provider did not take the code")
			return
		}
		a.refuse(w, r, http.StatusBadGateway, msgNoAnswer, "the code exchange failed", "error", code)
		return
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		a.refuse(w, r, http.StatusBadGateway, msgNoAnswer, "no ID token")
		return
	}
	idt, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		// go-oidc's errors name the check that failed, never the token.
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the ID token is not valid", "err", err)
		return
	}
	var cl claims
	switch {
	case subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(l.Nonce)) != 1:
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the nonce does not match")
		return
	case idt.Subject == "":
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the ID token names no subject")
		return
	case idt.Claims(&cl) != nil:
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the ID token's claims do not parse")
		return
	case len(idt.Audience) > 1 && cl.AuthorizedBy != a.oauth.ClientID:
		a.refuse(w, r, http.StatusForbidden, msgRefused, "the ID token is for several audiences and not authorized for the broker")
		return
	}
	authTime := received
	if cl.AuthTime > 0 {
		authTime = earlier(time.Unix(int64(cl.AuthTime), 0), received)
	}
	if l.MaxAge > 0 && received.Sub(authTime) > l.MaxAge+clockSkew {
		a.refuse(w, r, http.StatusForbidden, msgNotFresh, "the provider did not sign the person in again")
		return
	}
	s := Session{
		Subject: idt.Subject, Issuer: idt.Issuer, Email: cl.Email,
		EmailVerified: isTrue(cl.EmailVerified), Groups: slices.Clone(cl.Groups),
		AuthTime: authTime,
	}
	if !a.startSession(w, r, s) {
		return
	}
	a.log.InfoContext(ctx, "signed in", "issuer", idt.Issuer, "fresh", l.MaxAge > 0)
	http.Redirect(w, r, l.ReturnTo, http.StatusSeeOther)
}

// startSession stores s under a new random id and sets the session cookie,
// after deleting any session the request already had, so no id chosen
// before the sign-in survives it.
func (a *Auth) startSession(w http.ResponseWriter, r *http.Request, s Session) bool {
	ctx := r.Context()
	if old, err := r.Cookie(sessionCookie); err == nil {
		if err := a.store.DeleteSession(ctx, storeKey(old.Value)); err != nil {
			a.refuse(w, r, http.StatusInternalServerError, msgBroken, "the old session was not deleted", "err", err)
			return false
		}
	}
	now := a.now()
	s.Created, s.LastSeen = now, now
	s.FormToken = newID()
	s.ExpiresAt = a.expiry(s)
	id := newID()
	if err := a.store.PutSession(ctx, storeKey(id), s); err != nil {
		status, msg := http.StatusInternalServerError, msgBroken
		if errors.Is(err, ErrFull) {
			status, msg = http.StatusServiceUnavailable, msgBusy
		}
		a.refuse(w, r, status, msg, "the session was not stored", "err", err)
		return false
	}
	setCookie(w, sessionCookie, id, int(a.absolute/time.Second))
	return true
}

// expiry is when s ends unless used again: the earlier of its idle and
// absolute ends.
func (a *Auth) expiry(s Session) time.Time {
	return earlier(s.LastSeen.Add(a.idle), s.Created.Add(a.absolute))
}

// refuse logs why a sign-in was refused and shows the person msg.
func (a *Auth) refuse(w http.ResponseWriter, r *http.Request, status int, msg, why string, args ...any) {
	a.log.WarnContext(r.Context(), "sign-in refused: "+why, args...)
	page(w, status, msg)
}

// isTrue reads an email_verified claim, which some providers send as the
// string "true".
func isTrue(raw json.RawMessage) bool {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && s == "true"
}

// earlier returns the earlier of t and u.
func earlier(t, u time.Time) time.Time {
	if u.Before(t) {
		return u
	}
	return t
}
