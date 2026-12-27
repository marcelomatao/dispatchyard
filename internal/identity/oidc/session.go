package oidc

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"
)

// The messages of the session pages.
const (
	msgSignedOut    = "You are signed out."
	msgSignIn       = "Sign in to continue."
	msgNotFromBoard = "This sign-out was not sent from the board: sign out from a page of the board."
)

// sessionKey is the context key of the Session RequireSignIn found.
type sessionKey struct{}

// SessionFrom returns the session RequireSignIn or RequireFreshSignIn put in
// ctx, and whether there is one.
func SessionFrom(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	return s, ok
}

// ContextWithSession returns ctx holding s, as RequireSignIn leaves it for
// the handlers it guards. It is for those handlers' tests.
func ContextWithSession(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// RequireSignIn calls next with the person's session in the request's
// context (see SessionFrom). Without a live session it sends a GET or HEAD
// to sign in and come back, and answers any other method 401. A page's event
// stream is answered 401 too, since it cannot show a sign-in page, and does
// not count as use of the session, since the browser opens it by itself.
func (a *Auth) RequireSignIn(next http.Handler) http.Handler {
	return a.RequireFreshSignIn(0, next)
}

// RequireFreshSignIn is RequireSignIn that also wants the person's last
// sign-in at the provider to be no older than maxAge; zero means any age.
// When it is older, a GET or HEAD is sent to sign in again with max_age and
// prompt=login, and any other method is answered 401.
func (a *Auth) RequireFreshSignIn(maxAge time.Duration, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := a.current(r)
		var fresh time.Duration
		if ok && maxAge > 0 && a.now().Sub(s.AuthTime) > maxAge {
			ok, fresh = false, maxAge
		}
		if ok {
			next.ServeHTTP(w, r.WithContext(ContextWithSession(r.Context(), s)))
			return
		}
		noStore(w)
		if r.Method != http.MethodGet && r.Method != http.MethodHead || isStream(r) {
			page(w, http.StatusUnauthorized, msgSignIn)
			return
		}
		http.Redirect(w, r, LoginURL(r.URL.RequestURI(), fresh), http.StatusSeeOther)
	})
}

// isStream reports whether r is a browser's EventSource opening a stream.
func isStream(r *http.Request) bool { return r.Header.Get("Accept") == "text/event-stream" }

// current returns the live session the request's cookie names, after
// marking it used, unless r opens an event stream.
func (a *Auth) current(r *http.Request) (Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return Session{}, false
	}
	ctx, key := r.Context(), storeKey(c.Value)
	s, err := a.store.Session(ctx, key)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			a.log.ErrorContext(ctx, "session not read", "err", err)
		}
		return Session{}, false
	}
	// The store keeps an entry until its ExpiresAt; the lifetimes are
	// checked again here, so shorter ones apply to sessions made before.
	now := a.now()
	if !now.Before(a.expiry(s)) {
		if err := a.store.DeleteSession(ctx, key); err != nil {
			a.log.ErrorContext(ctx, "expired session not deleted", "err", err)
		}
		return Session{}, false
	}
	if isStream(r) {
		s.ExpiresAt = a.expiry(s)
		return s, true
	}
	s.LastSeen = now
	s.ExpiresAt = a.expiry(s)
	if err := a.store.TouchSession(ctx, key, s.LastSeen, s.ExpiresAt); err != nil {
		// Signed out while this request was on its way.
		return Session{}, false
	}
	return s, true
}

// handleLogout ends the session on the server, deletes the cookie and tells
// the person they are signed out, once the form posts the session's form
// token: a post another site's page makes ends nothing. A request whose
// cookie names no live session only has the cookie deleted.
func (a *Auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if c, err := r.Cookie(sessionCookie); err == nil {
		ctx, key := r.Context(), storeKey(c.Value)
		s, err := a.store.Session(ctx, key)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			a.log.ErrorContext(ctx, "session not read at sign-out", "err", err)
			page(w, http.StatusInternalServerError, msgBroken)
			return
		case !sameToken(r.PostFormValue("token"), s.FormToken):
			a.log.WarnContext(ctx, "sign-out without the session's form token refused")
			page(w, http.StatusForbidden, msgNotFromBoard)
			return
		default:
			if err := a.store.DeleteSession(ctx, key); err != nil {
				a.log.ErrorContext(ctx, "session not deleted at sign-out", "err", err)
				page(w, http.StatusInternalServerError, msgBroken)
				return
			}
			a.log.InfoContext(ctx, "signed out")
		}
	}
	setCookie(w, sessionCookie, "", -1)
	page(w, http.StatusOK, msgSignedOut)
}

// sameToken reports whether sent is the session's form token, which must
// not be empty, in time that does not depend on where they differ.
func sameToken(sent, token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(sent), []byte(token)) == 1
}
