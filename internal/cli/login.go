package cli

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	// loginMaxAge is the max_age an ordinary sign-in asks for: the oldest
	// sign-in at the provider it takes, and the reason the provider sends
	// auth_time. A fresh sign-in asks for 0, so the person signs in again.
	loginMaxAge = 12 * time.Hour
	// loginSkew is how far the provider's clock may be from this one.
	loginSkew = time.Minute
	// providerTimeout bounds each call to the provider, and
	// maxProviderResponse each of its answers.
	providerTimeout     = 30 * time.Second
	maxProviderResponse = 1 << 20
	// callbackPath is the loopback redirect's path.
	callbackPath = "/callback"
)

// loginConfig configures signIn.
type loginConfig struct {
	// Issuer is the provider's issuer URL and ClientID the public client
	// the person signs in with, which the broker must accept: its own.
	Issuer, ClientID string
	// Scopes are asked for besides openid and email, such as Dex's
	// "groups", which some providers need to send the groups claim.
	Scopes []string
	// Fresh asks the provider to have the person sign in again now.
	Fresh bool
	// Timeout bounds the whole sign-in, the person's part included.
	Timeout time.Duration
	// Show is given the address the person opens in a browser to sign in.
	Show func(authURL string)
	// HTTPClient calls the provider; nil means a client with a timeout.
	// Either way, answers over a megabyte are cut off.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// signIn signs a person in at the provider with the authorization code
// flow, PKCE (S256) and a redirect to a loopback port of this machine,
// and returns their ID token once it checks out: signed by the provider,
// issued by it for the client, not expired, with the nonce this sign-in
// sent and an auth_time no older than the max_age it asked for.
func signIn(ctx context.Context, cfg loginConfig) (storedToken, error) {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	start := now()
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	ctx = gooidc.ClientContext(ctx, providerClient(cfg.HTTPClient))
	provider, err := gooidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return storedToken{}, fmt.Errorf("the sign-in provider: %w", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return storedToken{}, fmt.Errorf("listen for the sign-in: %w", err)
	}
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams // a public client has no secret
	conf := oauth2.Config{
		ClientID: cfg.ClientID, Endpoint: endpoint,
		RedirectURL: "http://" + ln.Addr().String() + callbackPath,
		Scopes:      append([]string{gooidc.ScopeOpenID, "email"}, cfg.Scopes...),
	}
	maxAge := loginMaxAge
	if cfg.Fresh {
		maxAge = 0
	}
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	cb := newCallback(state)
	stopServing := serveCallback(ln, cb)
	// The endpoint is the provider's text: shown cleaned, like any other.
	cfg.Show(cleanLine(conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), gooidc.Nonce(nonce),
		oauth2.SetAuthURLParam("max_age", strconv.FormatInt(int64(maxAge/time.Second), 10)))))
	code, err := cb.wait(ctx)
	stopServing(ctx)
	if err != nil {
		return storedToken{}, err
	}
	tok, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return storedToken{}, fmt.Errorf("the sign-in provider: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return storedToken{}, errors.New("the sign-in provider gave no ID token")
	}
	return checkIDToken(ctx, provider, cfg, raw, nonce, checkTimes{start: start, now: now, maxAge: maxAge})
}

// checkTimes are what an ID token's auth_time is checked against.
type checkTimes struct {
	start  time.Time
	now    func() time.Time
	maxAge time.Duration
}

// idClaims are the claims of an ID token signIn reads beyond go-oidc's.
type idClaims struct {
	AuthTime      float64 `json:"auth_time"`
	AuthorizedBy  string  `json:"azp"`
	Email         string  `json:"email"`
	EmailVerified any     `json:"email_verified"`
}

// checkIDToken checks raw as signIn says, and returns it as a storedToken.
func checkIDToken(ctx context.Context, p *gooidc.Provider, cfg loginConfig, raw, nonce string,
	times checkTimes,
) (storedToken, error) {
	idt, err := p.Verifier(&gooidc.Config{ClientID: cfg.ClientID, Now: times.now}).Verify(ctx, raw)
	if err != nil {
		return storedToken{}, fmt.Errorf("the ID token: %w", err)
	}
	var cl idClaims
	switch {
	case subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1:
		return storedToken{}, errors.New("the ID token: its nonce is not this sign-in's")
	case idt.Subject == "":
		return storedToken{}, errors.New("the ID token: it names no subject")
	case idt.Claims(&cl) != nil:
		return storedToken{}, errors.New("the ID token: its claims do not parse")
	case len(idt.Audience) > 1 && cl.AuthorizedBy != cfg.ClientID:
		return storedToken{}, errors.New("the ID token: it is for several audiences, and its azp is not this client")
	case cl.AuthTime <= 0:
		return storedToken{}, errors.New("the ID token has no auth_time, though the sign-in asked for max_age")
	}
	authTime := time.Unix(int64(cl.AuthTime), 0).UTC()
	switch {
	case times.maxAge == 0 && authTime.Before(times.start.Add(-loginSkew)):
		return storedToken{}, errors.New("the sign-in provider did not ask you to sign in again: " +
			"its auth_time is before this sign-in started")
	case times.now().Sub(authTime) > times.maxAge+loginSkew:
		return storedToken{}, errors.New("the ID token's auth_time is older than the max_age the sign-in asked for")
	}
	name := idt.Subject
	if verified, _ := cl.EmailVerified.(bool); (verified || cl.EmailVerified == "true") && cl.Email != "" {
		name = cl.Email
	}
	return storedToken{
		Issuer: idt.Issuer, ClientID: cfg.ClientID, IDToken: raw, Name: name,
		Expiry: idt.Expiry.UTC(), AuthTime: authTime,
	}, nil
}

// callback receives the provider's redirect back, once.
type callback struct {
	state string
	once  sync.Once
	done  chan struct{}
	code  string
	err   error
}

func newCallback(state string) *callback {
	return &callback{state: state, done: make(chan struct{})}
}

// ServeHTTP takes the first redirect back: a code with this sign-in's
// state, or the provider's error. Any other request is turned away.
func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet || r.URL.Path != callbackPath {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	var code string
	var err error
	switch {
	case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(c.state)) != 1:
		err = errors.New("the sign-in came back with another state: start it again")
	case q.Get("error") != "":
		err = fmt.Errorf("the sign-in provider refused: %s: %s",
			cleanLine(limit(q.Get("error"), 100)), cleanLine(limit(q.Get("error_description"), 300)))
	case q.Get("code") == "":
		err = errors.New("the sign-in came back with no code")
	default:
		code = q.Get("code")
	}
	first := false
	c.once.Do(func() {
		first, c.code, c.err = true, code, err
		close(c.done)
	})
	switch {
	case !first:
		http.Error(w, "This sign-in is over.", http.StatusBadRequest)
	case err != nil:
		http.Error(w, "The sign-in failed; the terminal says why.", http.StatusBadRequest)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "Signed in. You can close this tab and go back to the terminal.\n")
	}
}

// wait returns the code, or why there is none.
func (c *callback) wait(ctx context.Context) (string, error) {
	select {
	case <-c.done:
		return c.code, c.err
	case <-ctx.Done():
		return "", fmt.Errorf("no sign-in came back: %w", ctx.Err())
	}
}

// serveCallback serves cb on ln until the returned function is called,
// which also waits for the server to stop, even once ctx is done.
func serveCallback(ln net.Listener, cb http.Handler) (stop func(ctx context.Context)) {
	srv := &http.Server{Handler: cb, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ln) // ErrServerClosed, or the listener's error once closed
	}()
	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close() // the page was sent or never will be
		}
		<-served
	}
}

// providerClient returns client, or a new one with a timeout, with answers
// over maxProviderResponse cut off.
func providerClient(client *http.Client) *http.Client {
	c := &http.Client{Timeout: providerTimeout}
	if client != nil {
		c = new(http.Client)
		*c = *client
	}
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = limitedTransport{base: base}
	return c
}

// limitedTransport cuts every response body off at maxProviderResponse.
type limitedTransport struct {
	base http.RoundTripper
}

func (t limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = limitedBody{Reader: io.LimitReader(resp.Body, maxProviderResponse), Closer: resp.Body}
	return resp, nil
}

type limitedBody struct {
	io.Reader
	io.Closer
}

// limit cuts s to at most n bytes.
func limit(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}
