package oidc

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// maxFresh bounds the max_age a sign-in may ask for, and maxReturn the
// length of the page to return to.
const (
	maxFresh  = 24 * time.Hour
	maxReturn = 2048
)

// LoginURL is the broker's address that signs a person in and then takes
// them to returnTo, a path on the broker. A maxAge above zero asks the
// provider for a sign-in no older than that, with prompt=login.
func LoginURL(returnTo string, maxAge time.Duration) string {
	q := url.Values{"return": {returnTo}}
	if maxAge > 0 {
		q.Set("max_age", strconv.FormatInt(int64(maxAge/time.Second), 10))
	}
	return LoginPath + "?" + q.Encode()
}

// handleLogin starts a sign-in: it stores a new Login under a random id,
// puts the id in the login cookie and sends the person to the provider with
// the state, nonce and PKCE challenge.
func (a *Auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	q := r.URL.Query()
	var maxAge time.Duration
	if v := q.Get("max_age"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 || n > int64(maxFresh/time.Second) {
			page(w, http.StatusBadRequest, msgBadRequest)
			return
		}
		maxAge = time.Duration(n) * time.Second
	}
	id := newID()
	l := Login{
		State: newID(), Nonce: newID(), Verifier: oauth2.GenerateVerifier(),
		ReturnTo: safeReturn(q.Get("return")), MaxAge: maxAge,
		ExpiresAt: a.now().Add(loginTimeout),
	}
	if err := a.store.PutLogin(r.Context(), storeKey(id), l); err != nil {
		a.log.WarnContext(r.Context(), "sign-in not started", "err", err)
		if errors.Is(err, ErrFull) {
			page(w, http.StatusServiceUnavailable, msgBusy)
			return
		}
		page(w, http.StatusInternalServerError, msgBroken)
		return
	}
	opts := []oauth2.AuthCodeOption{
		oauth2.S256ChallengeOption(l.Verifier),
		oauth2.SetAuthURLParam("nonce", l.Nonce),
	}
	if maxAge > 0 {
		opts = append(opts,
			oauth2.SetAuthURLParam("max_age", strconv.FormatInt(int64(maxAge/time.Second), 10)),
			oauth2.SetAuthURLParam("prompt", "login"))
	}
	setCookie(w, loginCookie, id, int(loginTimeout/time.Second))
	http.Redirect(w, r, a.oauth.AuthCodeURL(l.State, opts...), http.StatusFound)
}

// safeReturn returns s when it is a path on the broker itself, and the
// board otherwise, so a sign-in link can never send a person to another
// site. It refuses anything a browser might read as another host ("//x",
// "/\x"), any scheme, control characters, and the sign-in routes.
func safeReturn(s string) string {
	if s == "" || len(s) > maxReturn || !strings.HasPrefix(s, "/") ||
		strings.HasPrefix(s, "//") || strings.ContainsAny(s, `\`) ||
		strings.HasPrefix(s, "/auth/") {
		return defaultPage
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return defaultPage
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return defaultPage
	}
	return s
}

// setCookie sets a cookie of the package: __Host-, Secure, HttpOnly,
// SameSite=Lax, Path=/. A maxAge below zero deletes it.
func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// noStore keeps a response out of every cache, and its address out of the
// Referer of the next request.
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}
