package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// testClientID and testClientSecret are the fake provider's only client.
const (
	testClientID     = "dispatchyard"
	testClientSecret = "test-client-secret"
	testPublicURL    = "https://dispatchyard.example.test"
	testAccessToken  = "fake-access-token-xyzzy"
)

// authRequest is what the broker sent to the fake provider's authorization
// endpoint.
type authRequest struct {
	ClientID, RedirectURI, ResponseType, Scope string
	State, Nonce, Challenge, ChallengeMethod   string
	MaxAge, Prompt                             string
}

// fakeProvider is an OpenID Connect provider on a loopback TLS server. Its
// authorization endpoint answers at once with a code, as if the person had
// signed in; its token endpoint checks the client, the redirect URI and the
// PKCE verifier, and returns an ID token signed with its RSA key. Tests
// change the ID token's claims with claims.
type fakeProvider struct {
	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey

	mu       sync.Mutex
	codes    map[string]authRequest
	requests []authRequest
	// claims, when set, changes the claims of each ID token issued.
	claims func(c map[string]any)
	// now is the provider's clock for iat and exp.
	now func() time.Time
	// tokenStatus, when set, is the token endpoint's answer instead.
	tokenStatus int
	// noIDToken leaves the ID token out of the token endpoint's answer.
	noIDToken bool
	// signKey, when set, signs ID tokens instead of the published key.
	signKey *rsa.PrivateKey
	// groupsScope, when set, is the scope without which the ID token has
	// no groups claim, as Dex does with its scope "groups".
	groupsScope string
}

func newFakeProvider(t *testing.T, now func() time.Time) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{t: t, key: key, codes: make(map[string]authRequest), now: now}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /keys", p.keys)
	mux.HandleFunc("GET /auth", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeProvider) issuer() string { return p.srv.URL }

func (p *fakeProvider) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                p.issuer(),
		"authorization_endpoint":                p.issuer() + "/auth",
		"token_endpoint":                        p.issuer() + "/token",
		"jwks_uri":                              p.issuer() + "/keys",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

func (p *fakeProvider) keys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig",
	}}})
}

func (p *fakeProvider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := authRequest{
		ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		ResponseType: q.Get("response_type"), Scope: q.Get("scope"),
		State: q.Get("state"), Nonce: q.Get("nonce"),
		Challenge: q.Get("code_challenge"), ChallengeMethod: q.Get("code_challenge_method"),
		MaxAge: q.Get("max_age"), Prompt: q.Get("prompt"),
	}
	code := rand.Text()
	p.mu.Lock()
	p.codes[code] = req
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	back, err := url.Parse(req.RedirectURI)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", req.State)
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *fakeProvider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	req, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	status, noIDToken := p.tokenStatus, p.noIDToken
	p.mu.Unlock()
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "server_error"})
		return
	}
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	case id != testClientID || secret != testClientSecret:
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	case r.PostForm.Get("grant_type") != "authorization_code",
		r.PostForm.Get("redirect_uri") != req.RedirectURI,
		req.ChallengeMethod != "S256",
		base64.RawURLEncoding.EncodeToString(sum[:]) != req.Challenge:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	now := p.now()
	claims := map[string]any{
		"iss": p.issuer(), "sub": "person-1", "aud": testClientID,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": req.Nonce,
		"email": "ada@example.test", "email_verified": true,
		"groups": []string{"operators"},
	}
	if p.groupsScope != "" && !slices.Contains(strings.Fields(req.Scope), p.groupsScope) {
		delete(claims, "groups")
	}
	if p.claims != nil {
		p.claims(claims)
	}
	answer := map[string]any{
		"access_token": testAccessToken, "token_type": "Bearer", "expires_in": 3600,
	}
	if !noIDToken {
		answer["id_token"] = p.sign(claims)
	}
	writeJSON(w, http.StatusOK, answer)
}

// sign returns claims as a compact JWT signed with the provider's key.
func (p *fakeProvider) sign(claims map[string]any) string {
	key := p.key
	if p.signKey != nil {
		key = p.signKey
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
