//go:build integration

package postgres

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// broker is one broker's sign-in, with its own pool on the shared schema,
// as a broker process has, and a page that needs a signed-in person.
type broker struct {
	t   *testing.T
	mux *http.ServeMux
}

func (f *fixture) broker(t *testing.T, issuer string, client *http.Client) *broker {
	t.Helper()
	store, err := NewSessionStore(t.Context(), f.pool(t, f.app), f.schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := oidc.New(t.Context(), oidc.Config{
		Issuer: issuer, ClientID: "dispatchyard", ClientSecret: "test-secret",
		PublicURL: "https://dy.example.test", HTTPClient: client, Store: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	auth.Register(mux)
	mux.Handle("GET /whoami", auth.RequireSignIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, _ := oidc.SessionFrom(r.Context())
		_, _ = w.Write([]byte(s.Subject))
	})))
	return &broker{t: t, mux: mux}
}

// do sends method path with the session cookie id, and a form for a post.
func (b *broker) do(method, path, id string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(b.t.Context(), method, "https://dy.example.test"+path,
		strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.AddCookie(&http.Cookie{Name: "__Host-dispatchyard_session", Value: id})
	rec := httptest.NewRecorder()
	b.mux.ServeHTTP(rec, req)
	return rec
}

func (b *broker) wantSignedIn(what, id string) {
	b.t.Helper()
	if rec := b.do(http.MethodGet, "/whoami", id, nil); rec.Code != http.StatusOK || rec.Body.String() != "ada" {
		b.t.Errorf("%s: GET /whoami = %d %q, want 200 ada", what, rec.Code, rec.Body.String())
	}
}

func (b *broker) wantSignedOut(what, id string) {
	b.t.Helper()
	if rec := b.do(http.MethodGet, "/whoami", id, nil); rec.Code != http.StatusSeeOther {
		b.t.Errorf("%s: GET /whoami = %d, want 303 to sign in", what, rec.Code)
	}
}

// TestIntegrationSessionsOutliveTheBroker checks people's sessions in
// cluster mode: a session survives the broker's restart, works on a second
// broker, and is gone everywhere after sign-out.
func TestIntegrationSessionsOutliveTheBroker(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{PublicKey: key.Public(), KeyID: "k1", Algorithm: "RS256"}}}
	provider := httptest.NewTLSServer(idp)
	t.Cleanup(provider.Close)
	idp.SetIssuer(provider.URL)

	// A session as the callback starts one: under the SHA-256 of the
	// cookie's random id.
	id := rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(id))
	now := time.Now()
	first := f.broker(t, provider.URL, provider.Client())
	store, err := NewSessionStore(t.Context(), f.pool(t, f.app), f.schema, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutSession(t.Context(), hex.EncodeToString(sum[:]), oidc.Session{
		Subject: "ada", Issuer: provider.URL, AuthTime: now, Created: now, LastSeen: now,
		ExpiresAt: now.Add(time.Hour), FormToken: "form-token",
	}); err != nil {
		t.Fatal(err)
	}
	var raw int
	if err := f.super.QueryRow(t.Context(), "SELECT count(*) FROM "+ident(f.schema)+".sessions WHERE key = $1",
		id).Scan(&raw); err != nil || raw != 0 {
		t.Fatalf("the table holds the cookie's own id (%d rows, %v), want only its hash", raw, err)
	}
	first.wantSignedIn("the broker that started the session", id)

	restarted := f.broker(t, provider.URL, provider.Client())
	restarted.wantSignedIn("the same broker after a restart", id)
	second := f.broker(t, provider.URL, provider.Client())
	second.wantSignedIn("a second broker", id)

	if rec := second.do(http.MethodPost, "/auth/logout", id, url.Values{"token": {"form-token"}}); rec.Code != http.StatusOK {
		t.Fatalf("sign-out on the second broker = %d, want 200", rec.Code)
	}
	first.wantSignedOut("the first broker after sign-out on the second", id)
	restarted.wantSignedOut("the restarted broker after sign-out", id)
	second.wantSignedOut("the second broker after its sign-out", id)
	var n int
	if err := f.super.QueryRow(t.Context(), "SELECT count(*) FROM "+ident(f.schema)+".sessions").Scan(&n); err != nil || n != 0 {
		t.Errorf("after sign-out the table holds %d sessions (%v), want none", n, err)
	}
}
