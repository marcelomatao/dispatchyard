package httptransport

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// headerAuth names a caller by their "authorization" metadata, "Test" and
// a role, as the admin API's authenticators read a call; a caller
// without one is no one. It reads the peer too, for the test of Caller.Peer.
type headerAuth struct{}

func (headerAuth) Authenticate(ctx context.Context, method string) (context.Context, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) != 1 || method != "GET "+EventsPath {
		return nil, errors.New("not signed in")
	}
	name, ok := strings.CutPrefix(vals[0], "Test ")
	if !ok {
		return nil, errors.New("not signed in")
	}
	var roles []role.Role
	if r, err := role.ParseRole(name); err == nil {
		roles = append(roles, r)
	}
	if p, ok := peer.FromContext(ctx); ok {
		name += " from " + p.Addr.String()
	}
	return role.NewContext(ctx, role.NewIdentity(name, 0, roles...)), nil
}

// whoCalls answers with the caller's name.
var whoCalls = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	id, _ := role.FromContext(r.Context())
	_, _ = w.Write([]byte(id.Name))
})

func serveAPI(t *testing.T, h http.Handler, authorization string, cookieSession bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://dy.example.test"+EventsPath, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if cookieSession {
		req = req.WithContext(oidc.ContextWithSession(req.Context(), oidc.Session{Subject: "p", Groups: viewers}))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The event stream on the pages' listener takes the bearer token the
// admin API takes, never the browser's sign-in, and the role check the
// permissions table gives it.
func TestWebServesTheEventsToBearers(t *testing.T) {
	s := fakeSignIn{signedIn: true, session: oidc.Session{Subject: "p", Groups: viewers}}
	h := NewWebHandler(s, testRoles(t), Board{}, WithEvents(Caller{Auth: headerAuth{}}, whoCalls))
	for _, tc := range []struct {
		name, authorization string
		cookie              bool
		code                int
		body                string
	}{
		{"a viewer", "Test viewer", false, http.StatusOK, "viewer"},
		{"an auditor", "Test auditor", false, http.StatusOK, "auditor"},
		{"no role", "Test nobody", false, http.StatusForbidden, "permission denied"},
		{"no token", "", false, http.StatusUnauthorized, "sign-in required"},
		{"a browser's sign-in only", "", true, http.StatusUnauthorized, "sign-in required"},
	} {
		rec := serveAPI(t, h, tc.authorization, tc.cookie)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, rec.Code, rec.Body.String(), tc.code, tc.body)
		}
		if tc.code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: WWW-Authenticate = %q, want Bearer", tc.name, rec.Header().Get("WWW-Authenticate"))
		}
	}
}

// Without the stream configured, its route answers 503 to callers it lets
// through, and still refuses the others.
func TestWebEventsWithoutAStream(t *testing.T) {
	h := NewWebHandler(fakeSignIn{}, testRoles(t), Board{}, WithEvents(Caller{Auth: headerAuth{}}, nil))
	if rec := serveAPI(t, h, "Test viewer", false); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a viewer: %d, want 503", rec.Code)
	}
	if rec := serveAPI(t, NewWebHandler(fakeSignIn{}, testRoles(t), Board{}), "Test viewer", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("no caller configured: %d, want 401", rec.Code)
	}
}

// Caller hands the authenticator the connection's peer when it can say.
func TestCallerPassesThePeer(t *testing.T) {
	addr := &net.UnixAddr{Name: "@test", Net: "unix"}
	c := Caller{Auth: headerAuth{}, Peer: func(*http.Request) (net.Addr, bool) { return addr, true }}
	rec := serveAPI(t, c.Require("GET "+EventsPath, role.Events, whoCalls), "Test viewer", false)
	if rec.Code != http.StatusOK || rec.Body.String() != "viewer from @test" {
		t.Errorf("%d %q, want the viewer from the peer", rec.Code, rec.Body.String())
	}
}

// The API routes alone, for the local socket: the same checks, and no
// pages.
func TestAPIHandlerServesOnlyTheAPI(t *testing.T) {
	h := NewAPIHandler(Caller{Auth: headerAuth{}}, whoCalls)
	for authorization, want := range map[string]int{
		"Test viewer": http.StatusOK, "Test nobody": http.StatusForbidden, "": http.StatusUnauthorized,
	} {
		if rec := serveAPI(t, h, authorization, false); rec.Code != want {
			t.Errorf("%q: %d, want %d", authorization, rec.Code, want)
		}
	}
	for _, path := range []string{"/board", "/", oidc.LoginPath} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://localhost"+path, nil)
		req.Header.Set("Authorization", "Test viewer")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, rec.Code)
		}
	}
}
