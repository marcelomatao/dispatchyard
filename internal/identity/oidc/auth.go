package oidc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// The routes Register serves, and the page a person lands on by default.
const (
	LoginPath    = "/auth/login"
	CallbackPath = "/auth/callback"
	LogoutPath   = "/auth/logout"
	defaultPage  = "/board"
)

// The cookies. The session cookie holds only a random id, and the login
// cookie the sign-in under way, sealed. The __Host- prefix makes the browser
// refuse them unless they are Secure, have Path=/ and no Domain, so no other
// host or plain-http page can set or read them.
const (
	sessionCookie = "__Host-dispatchyard_session"
	loginCookie   = "__Host-dispatchyard_login"
)

// The lifetimes.
const (
	// DefaultIdleTimeout ends a session not used for this long.
	DefaultIdleTimeout = 2 * time.Hour
	// DefaultAbsoluteTimeout ends a session this long after its sign-in,
	// however much it is used.
	DefaultAbsoluteTimeout = 12 * time.Hour
	// loginTimeout is how long a person has to finish signing in at the
	// provider.
	loginTimeout = 10 * time.Minute
	// providerTimeout bounds each call to the provider, and
	// maxProviderResponse each of its answers.
	providerTimeout     = 10 * time.Second
	maxProviderResponse = 1 << 20
)

// ErrConfig marks a Config that New cannot use.
var ErrConfig = errors.New("oidc: invalid config")

// Config configures New.
type Config struct {
	// Issuer is the provider's https issuer URL, ClientID and ClientSecret
	// the broker's client there.
	Issuer       string
	ClientID     string
	ClientSecret string
	// PublicURL is the https address people reach the broker at, with no
	// path. The provider sends them back to PublicURL + CallbackPath.
	PublicURL string
	// Store keeps sessions. Nil means a new MemoryStore.
	Store Store
	// LoginKey seals the sign-ins under way, which travel in the login
	// cookie so that starting one holds nothing on the server. It is 32
	// bytes, and the same on every broker that the same people reach, so
	// a sign-in started on one finishes on another. Nil means a random key
	// for this process: a sign-in under way when it restarts starts again.
	LoginKey []byte
	// HTTPClient calls the provider. Nil means a client with a ten-second
	// timeout. Either way, answers over a megabyte are cut off.
	HTTPClient *http.Client
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// IdleTimeout and AbsoluteTimeout end a session; zero means
	// DefaultIdleTimeout and DefaultAbsoluteTimeout.
	IdleTimeout, AbsoluteTimeout time.Duration
	// Logger receives a line per sign-in, sign-out and refusal, never a
	// token, code or claim. Nil discards them.
	Logger *slog.Logger
	// GroupsScope, when set, is one more scope a sign-in asks for, which
	// the provider needs before it puts the groups claim in the ID token,
	// such as Dex's "groups". Empty asks for none, since some providers
	// refuse a scope they do not know.
	GroupsScope string
}

// Auth signs people in with OpenID Connect and keeps their sessions. Its
// routes go on a mux with Register; RequireSignIn and RequireFreshSignIn
// guard other handlers.
type Auth struct {
	oauth    oauth2.Config
	verifier *gooidc.IDTokenVerifier
	client   *http.Client
	store    Store
	logins   *loginSealer
	now      func() time.Time
	idle     time.Duration
	absolute time.Duration
	log      *slog.Logger
}

// New reads the provider's discovery document and returns an Auth for it.
// No error it returns holds the client secret.
func New(ctx context.Context, cfg Config) (*Auth, error) {
	if err := checkConfig(cfg); err != nil {
		return nil, err
	}
	a := &Auth{
		store: cfg.Store, now: cfg.Now, idle: cfg.IdleTimeout, absolute: cfg.AbsoluteTimeout,
		log: cfg.Logger,
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.store == nil {
		a.store = NewMemoryStore(a.now)
	}
	key := cfg.LoginKey
	if key == nil {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	logins, err := newLoginSealer(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	a.logins = logins
	if a.idle == 0 {
		a.idle = DefaultIdleTimeout
	}
	if a.absolute == 0 {
		a.absolute = DefaultAbsoluteTimeout
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	a.client = limitedClient(cfg.HTTPClient)

	provider, err := gooidc.NewProvider(gooidc.ClientContext(ctx, a.client), cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: read the provider's discovery document: %w", err)
	}
	a.oauth = oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  strings.TrimSuffix(cfg.PublicURL, "/") + CallbackPath,
		Scopes:       []string{gooidc.ScopeOpenID, "email", "profile"},
	}
	if cfg.GroupsScope != "" {
		a.oauth.Scopes = append(a.oauth.Scopes, cfg.GroupsScope)
	}
	a.verifier = provider.Verifier(&gooidc.Config{ClientID: cfg.ClientID, Now: a.now})
	return a, nil
}

// Router is where Register puts the sign-in routes; *http.ServeMux is one.
type Router interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

var _ Router = (*http.ServeMux)(nil)

// Register puts the sign-in routes on mux: GET LoginPath, GET CallbackPath
// and POST LogoutPath.
func (a *Auth) Register(mux Router) {
	mux.HandleFunc("GET "+LoginPath, a.handleLogin)
	mux.HandleFunc("GET "+CallbackPath, a.handleCallback)
	mux.HandleFunc("POST "+LogoutPath, a.handleLogout)
}

func checkConfig(cfg Config) error {
	var missing []string
	for _, f := range []struct{ name, v string }{
		{"issuer", cfg.Issuer}, {"client id", cfg.ClientID},
		{"client secret", cfg.ClientSecret}, {"public URL", cfg.PublicURL},
	} {
		if f.v == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: no %s", ErrConfig, strings.Join(missing, ", "))
	}
	if cfg.GroupsScope != "" && !isScopeToken(cfg.GroupsScope) {
		return fmt.Errorf("%w: the groups scope must be one scope, other than openid, email "+
			"and profile, of printable ASCII with no space, quote or backslash", ErrConfig)
	}
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("%w: the public URL must be https://host, with no path", ErrConfig)
	}
	return nil
}

// isScopeToken reports whether s is one scope token (RFC 6749, section
// 3.3) that a sign-in does not ask for already.
func isScopeToken(s string) bool {
	if s == gooidc.ScopeOpenID || s == "email" || s == "profile" {
		return false
	}
	for _, c := range []byte(s) {
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// limitedClient returns a copy of c, or a new client when c is nil, whose
// calls time out and whose answers are cut off past maxProviderResponse.
func limitedClient(c *http.Client) *http.Client {
	out := &http.Client{Timeout: providerTimeout}
	if c != nil {
		cp := *c
		out = &cp
		if out.Timeout == 0 {
			out.Timeout = providerTimeout
		}
	}
	next := out.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	out.Transport = limitedTransport{next: next}
	return out
}

// limitedTransport cuts each response body off at maxProviderResponse.
type limitedTransport struct{ next http.RoundTripper }

func (t limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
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
