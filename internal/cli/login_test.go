package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const loginClientID = "dispatchyard"

// providerRequest is what the command line sent to the fake provider's
// authorization endpoint.
type providerRequest struct {
	ClientID, RedirectURI, ResponseType, Scope string
	State, Nonce, Challenge, ChallengeMethod   string
	MaxAge                                     string
}

// loginProvider is an OpenID Connect provider on a loopback TLS server
// with one public client. Its authorization endpoint answers at once with
// a code, as if the person had signed in; its token endpoint checks the
// client, the redirect URI and the PKCE verifier, and returns an ID token
// signed with its key, whose claims a test may change.
type loginProvider struct {
	t   *testing.T
	srv *httptest.Server
	key *ecdsa.PrivateKey

	mu       sync.Mutex
	codes    map[string]providerRequest
	requests []providerRequest
	// verifiers are the PKCE verifiers the token endpoint was sent.
	verifiers []string
	// claims, when set, changes the claims of each ID token.
	claims func(c map[string]any)
	// redirect, when set, changes the query of the redirect back.
	redirect func(q url.Values)
	// authPath is the authorization endpoint's path as discovery gives
	// it; empty means /auth.
	authPath string
}

func newLoginProvider(t *testing.T) *loginProvider {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := &loginProvider{t: t, key: key, codes: make(map[string]providerRequest)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /keys", p.keys)
	mux.HandleFunc("GET /auth", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *loginProvider) issuer() string { return p.srv.URL }

func (p *loginProvider) discovery(w http.ResponseWriter, _ *http.Request) {
	authPath := p.authPath
	if authPath == "" {
		authPath = "/auth"
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"issuer":                                p.issuer(),
		"authorization_endpoint":                p.issuer() + authPath,
		"token_endpoint":                        p.issuer() + "/token",
		"jwks_uri":                              p.issuer() + "/keys",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"ES256"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

func (p *loginProvider) keys(w http.ResponseWriter, _ *http.Request) {
	respondJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "ES256", Use: "sig",
	}}})
}

func (p *loginProvider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := providerRequest{
		ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		ResponseType: q.Get("response_type"), Scope: q.Get("scope"),
		State: q.Get("state"), Nonce: q.Get("nonce"),
		Challenge: q.Get("code_challenge"), ChallengeMethod: q.Get("code_challenge_method"),
		MaxAge: q.Get("max_age"),
	}
	code := rand.Text()
	p.mu.Lock()
	p.codes[code] = req
	p.requests = append(p.requests, req)
	redirect := p.redirect
	p.mu.Unlock()
	back, err := url.Parse(req.RedirectURI)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	bq := url.Values{"code": {code}, "state": {req.State}}
	if redirect != nil {
		redirect(bq)
	}
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *loginProvider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	req, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	p.verifiers = append(p.verifiers, r.PostForm.Get("code_verifier"))
	change := p.claims
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok:
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	case r.PostForm.Get("client_id") != loginClientID || r.PostForm.Has("client_secret"):
		respondJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	case r.PostForm.Get("grant_type") != "authorization_code",
		r.PostForm.Get("redirect_uri") != req.RedirectURI,
		req.ChallengeMethod != "S256",
		base64.RawURLEncoding.EncodeToString(sum[:]) != req.Challenge:
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	now := time.Now()
	claims := map[string]any{
		"iss": p.issuer(), "sub": "person-1", "aud": loginClientID,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": req.Nonce,
		"auth_time": now.Unix(), "email": "ada@example.test", "email_verified": true,
	}
	if change != nil {
		change(claims)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"access_token": "fake-access-token", "token_type": "Bearer", "expires_in": 3600,
		"id_token": p.sign(claims),
	})
}

// sign returns claims as a compact JWT signed with the provider's key.
func (p *loginProvider) sign(claims map[string]any) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	if err != nil {
		p.t.Error(err)
		return ""
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		p.t.Error(err)
		return ""
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		p.t.Error(err)
		return ""
	}
	s, err := jws.CompactSerialize()
	if err != nil {
		p.t.Error(err)
	}
	return s
}

func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// login signs in at p with cfg's other fields, following the address it is
// shown with a client that trusts p, as a person's browser would. It
// returns the token signIn returned, the page the browser ended on and
// signIn's error.
func (p *loginProvider) login(t *testing.T, cfg loginConfig) (storedToken, string, error) {
	t.Helper()
	cfg.Issuer, cfg.ClientID, cfg.HTTPClient = p.issuer(), loginClientID, p.srv.Client()
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	browser := p.srv.Client()
	var page string
	var wg sync.WaitGroup
	defer wg.Wait()
	cfg.Show = func(authURL string) {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, authURL, nil)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := browser.Do(req)
			if err != nil {
				t.Errorf("the browser: %v", err)
				return
			}
			defer resp.Body.Close()
			var b strings.Builder
			_, _ = io.Copy(&b, resp.Body)
			page = b.String()
		})
	}
	tok, err := signIn(t.Context(), cfg)
	wg.Wait()
	return tok, page, err
}

func TestSignIn(t *testing.T) {
	p := newLoginProvider(t)
	start := time.Now().Add(-time.Second)
	tok, page, err := p.login(t, loginConfig{Scopes: []string{"groups"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "Signed in") {
		t.Errorf("the browser was shown %q, want a page saying they are signed in", page)
	}
	if tok.Issuer != p.issuer() || tok.ClientID != loginClientID || tok.Name != "ada@example.test" ||
		tok.IDToken == "" || tok.AuthTime.Before(start.Truncate(time.Second)) || !tok.Expiry.After(time.Now()) {
		t.Errorf("signIn() = %+v, want ada's token from the provider", tok)
	}

	if len(p.requests) != 1 || len(p.verifiers) != 1 {
		t.Fatalf("the provider saw %d sign-ins and %d token calls, want one each", len(p.requests), len(p.verifiers))
	}
	req := p.requests[0]
	redirect, err := url.Parse(req.RedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	if redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "" ||
		redirect.Port() == "0" || redirect.Path != "/callback" {
		t.Errorf("redirect_uri = %q, want http://127.0.0.1:<port>/callback", req.RedirectURI)
	}
	if req.ClientID != loginClientID || req.ResponseType != "code" || req.Scope != "openid email groups" {
		t.Errorf("the sign-in asked for %+v", req)
	}
	if req.MaxAge != "43200" {
		t.Errorf("max_age = %q, want 43200 so the provider sends auth_time", req.MaxAge)
	}
	if req.State == "" || req.Nonce == "" || req.State == req.Nonce {
		t.Errorf("state %q and nonce %q, want two different random values", req.State, req.Nonce)
	}
}

// The code is bound to a verifier the provider sees only at the token
// call, by its S256 challenge: a stolen code is no use alone.
func TestSignInUsesPKCE(t *testing.T) {
	p := newLoginProvider(t)
	if _, _, err := p.login(t, loginConfig{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.login(t, loginConfig{}); err != nil {
		t.Fatal(err)
	}
	for i, req := range p.requests {
		v := p.verifiers[i]
		sum := sha256.Sum256([]byte(v))
		if req.ChallengeMethod != "S256" || req.Challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			t.Errorf("sign-in %d: challenge %q by %q, want the S256 of verifier %q", i, req.Challenge, req.ChallengeMethod, v)
		}
		if len(v) < 43 {
			t.Errorf("sign-in %d: verifier %q is shorter than 43 characters", i, v)
		}
	}
	if p.verifiers[0] == p.verifiers[1] || p.requests[0].State == p.requests[1].State ||
		p.requests[0].Nonce == p.requests[1].Nonce {
		t.Error("two sign-ins used the same verifier, state or nonce")
	}
}

// A fresh sign-in asks with max_age=0 and wants an auth_time after it
// started, since a provider that did not ask the person again gives the
// old one.
func TestSignInFresh(t *testing.T) {
	p := newLoginProvider(t)
	if _, _, err := p.login(t, loginConfig{Fresh: true}); err != nil {
		t.Fatal(err)
	}
	if got := p.requests[0].MaxAge; got != "0" {
		t.Errorf("max_age = %q, want 0", got)
	}
	p.claims = func(c map[string]any) { c["auth_time"] = time.Now().Add(-5 * time.Minute).Unix() }
	_, _, err := p.login(t, loginConfig{Fresh: true})
	if err == nil || !strings.Contains(err.Error(), "did not ask you to sign in again") {
		t.Errorf("signIn() with an old auth_time = %v, want a refusal", err)
	}
}

func TestSignInRefuses(t *testing.T) {
	tests := []struct {
		name     string
		claims   func(c map[string]any)
		redirect func(q url.Values)
		want     string
	}{
		{name: "another nonce", claims: func(c map[string]any) { c["nonce"] = "replayed" }, want: "nonce"},
		{name: "no nonce", claims: func(c map[string]any) { delete(c, "nonce") }, want: "nonce"},
		{name: "another audience", claims: func(c map[string]any) { c["aud"] = "someone-else" }, want: "audience"},
		{
			name:   "several audiences, authorized for another",
			claims: func(c map[string]any) { c["aud"] = []string{loginClientID, "other"}; c["azp"] = "other" },
			want:   "azp",
		},
		{name: "another issuer", claims: func(c map[string]any) { c["iss"] = "https://evil.example.test" }, want: "different provider"},
		{name: "expired", claims: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, want: "expired"},
		{name: "no auth_time", claims: func(c map[string]any) { delete(c, "auth_time") }, want: "auth_time"},
		{
			name:   "auth_time older than max_age",
			claims: func(c map[string]any) { c["auth_time"] = time.Now().Add(-13 * time.Hour).Unix() },
			want:   "auth_time",
		},
		{name: "another state", redirect: func(q url.Values) { q.Set("state", "forged") }, want: "state"},
		{
			name: "the provider refused",
			redirect: func(q url.Values) {
				q.Del("code")
				q.Set("error", "access_denied")
				q.Set("error_description", "no\x1b[2J")
			},
			want: "access_denied: no",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newLoginProvider(t)
			p.claims, p.redirect = tt.claims, tt.redirect
			tok, _, err := p.login(t, loginConfig{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("signIn() = %+v, %v; want an error naming %q", tok, err, tt.want)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Errorf("the error holds an escape: %q", err)
			}
		})
	}
}

// With no one signing in, signIn gives up at its timeout.
func TestSignInTimesOut(t *testing.T) {
	p := newLoginProvider(t)
	_, err := signIn(t.Context(), loginConfig{
		Issuer: p.issuer(), ClientID: loginClientID, HTTPClient: p.srv.Client(),
		Timeout: 50 * time.Millisecond, Show: func(string) {},
	})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no sign-in") {
		t.Errorf("signIn() = %v, want a timeout", err)
	}
}

// login needs an https provider and client id, and takes only an https
// broker address with no path, before it starts any sign-in.
func TestRunLoginUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "no issuer", args: []string{"--client-id", "dy"}, want: "--issuer"},
		{name: "no client id", args: []string{"--issuer", "https://id.example.test"}, want: "--client-id"},
		{name: "plain http issuer", args: []string{"--issuer", "http://id.example.test", "--client-id", "dy"}, want: "https"},
		{
			name: "plain http broker",
			args: []string{"--issuer", "https://id.example.test", "--client-id", "dy", "--broker", "http://dy.example.test"},
			want: "https",
		},
		{
			name: "broker with a path",
			args: []string{"--issuer", "https://id.example.test", "--client-id", "dy", "--broker", "https://dy.example.test/x"},
			want: "no path",
		},
		{
			name: "an argument",
			args: []string{"--issuer", "https://id.example.test", "--client-id", "dy", "extra"},
			want: "unexpected argument",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), append([]string{"login"}, tt.args...), "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr %q, want it to name %q", stderr.String(), tt.want)
			}
		})
	}
}

// The address to sign in at comes from the provider's discovery document;
// it is cleaned before it is shown, like any text from outside.
func TestSignInShowsACleanAddress(t *testing.T) {
	p := newLoginProvider(t)
	p.authPath = "/auth\x1b]0;owned\x07"
	var shownURL string
	_, err := signIn(t.Context(), loginConfig{
		Issuer: p.issuer(), ClientID: loginClientID, HTTPClient: p.srv.Client(),
		Timeout: 50 * time.Millisecond, Show: func(u string) { shownURL = u },
	})
	if err == nil {
		t.Fatal("signIn() succeeded with no one signing in")
	}
	if !strings.HasPrefix(shownURL, p.issuer()+"/auth?") || strings.ContainsAny(shownURL, "\x1b\x07") {
		t.Errorf("signIn showed %q, want the address with the escape removed", shownURL)
	}
}

// Every error the command line prints is cleaned too, whatever it quotes.
func TestErrorsArePrintedClean(t *testing.T) {
	code, _, errOut := runCLI(t, "agents", "list", "--socket", "/nonexistent/\x1b[2Jdy.sock")
	if code != 1 || strings.Contains(errOut, "\x1b") || !strings.Contains(errOut, "dy.sock") {
		t.Errorf("exit %d, stderr %q; want the error with the escape removed", code, errOut)
	}
}
