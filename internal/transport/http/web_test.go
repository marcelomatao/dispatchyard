package httptransport

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// fakeSignIn signs everyone in as session, or no one when signedIn is false.
type fakeSignIn struct {
	signedIn bool
	session  oidc.Session
}

func (f fakeSignIn) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+oidc.LogoutPath, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("signed out"))
	})
}

func (f fakeSignIn) RequireSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.signedIn {
			http.Redirect(w, r, oidc.LoginURL(r.URL.RequestURI(), 0), http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r.WithContext(oidc.ContextWithSession(r.Context(), f.session)))
	})
}

func serveWeb(t *testing.T, s SignIn, method, target string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "https://dy.example.test"+target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	NewWebHandler(s).ServeHTTP(rec, req)
	return rec
}

func TestBoardShowsWhoIsSignedIn(t *testing.T) {
	tests := []struct {
		name    string
		session oidc.Session
		want    string
	}{
		{
			name:    "a verified email",
			session: oidc.Session{Subject: "person-1", Email: "ada@example.test", EmailVerified: true},
			want:    "signed in as ada@example.test",
		},
		{
			name:    "an email not verified shows the subject",
			session: oidc.Session{Subject: "person-1", Email: "ada@example.test"},
			want:    "signed in as person-1",
		},
		{
			name:    "the name is escaped",
			session: oidc.Session{Subject: `<script>alert("x")</script>`},
			want:    "signed in as &lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveWeb(t, fakeSignIn{signedIn: true, session: tc.session}, http.MethodGet, "/board", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("GET /board = %d, want 200 with %q:\n%s", rec.Code, tc.want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "<script>") {
				t.Errorf("the page holds the subject unescaped:\n%s", rec.Body)
			}
			if !strings.Contains(rec.Body.String(), `action="/auth/logout"`) {
				t.Errorf("the page has no sign-out form:\n%s", rec.Body)
			}
			for k, want := range map[string]string{
				"Content-Type":            "text/html; charset=utf-8",
				"Cache-Control":           "no-store",
				"X-Content-Type-Options":  "nosniff",
				"Content-Security-Policy": "default-src 'none'; form-action 'self'; frame-ancestors 'none'",
			} {
				if got := rec.Header().Get(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestBoardSendsStrangersToSignIn(t *testing.T) {
	rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/board", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != oidc.LoginURL("/board", 0) {
		t.Errorf("GET /board signed out = %d to %q, want 303 to sign in",
			rec.Code, rec.Header().Get("Location"))
	}
}

func TestWebRootGoesToTheBoard(t *testing.T) {
	rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board" {
		t.Errorf("GET / = %d to %q, want 303 to /board", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/nothing-here", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /nothing-here = %d, want 404", rec.Code)
	}
}

// TestWebRefusesCrossSiteWrites checks that another site cannot make a
// signed-in browser post to the broker, sign-out included.
func TestWebRefusesCrossSiteWrites(t *testing.T) {
	cross := http.Header{"Sec-Fetch-Site": {"cross-site"}}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodPost, oidc.LogoutPath, cross); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site POST %s = %d, want 403", oidc.LogoutPath, rec.Code)
	}
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodPost, oidc.LogoutPath, same); rec.Code != http.StatusOK {
		t.Errorf("same-origin POST %s = %d, want 200", oidc.LogoutPath, rec.Code)
	}
}
