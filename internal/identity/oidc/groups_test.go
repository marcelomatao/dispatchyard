package oidc

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// newTestAuthAsking is newTestAuth with GroupsScope set to scope, against
// a provider that sends the groups claim only when "groups" was asked for.
func newTestAuthAsking(t *testing.T, scope string) *testAuth {
	t.Helper()
	clock := newFakeClock()
	p := newFakeProvider(t, clock.Now)
	p.groupsScope = "groups"
	store := NewMemoryStore(clock.Now)
	a, err := New(t.Context(), Config{
		Issuer: p.issuer(), ClientID: testClientID, ClientSecret: testClientSecret,
		PublicURL: testPublicURL, Store: store, HTTPClient: p.srv.Client(), Now: clock.Now,
		GroupsScope: scope,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	mux := http.NewServeMux()
	a.Register(mux)
	return &testAuth{t: t, auth: a, provider: p, clock: clock, store: store, mux: mux}
}

// The scopes a sign-in asks for: openid, email and profile, and the groups
// scope only when one is set, since some providers refuse a scope they do
// not know.
func TestLoginAsksForTheGroupsScopeOnlyWhenSet(t *testing.T) {
	for name, tc := range map[string]struct {
		scope string
		want  []string
	}{
		"no groups scope": {"", []string{"email", "openid", "profile"}},
		"groups":          {"groups", []string{"email", "groups", "openid", "profile"}},
		"another name":    {"memberOf", []string{"email", "memberOf", "openid", "profile"}},
	} {
		t.Run(name, func(t *testing.T) {
			resp := newTestAuthAsking(t, tc.scope).get(LoginPath)
			loc, err := url.Parse(resp.Header.Get("Location"))
			if resp.StatusCode != http.StatusFound || err != nil {
				t.Fatalf("GET %s = %d to %q: %v", LoginPath, resp.StatusCode, loc, err)
			}
			got := strings.Fields(loc.Query().Get("scope"))
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("scope = %v, want %v", got, tc.want)
			}
		})
	}
}

// A provider that sends groups only for the groups scope: asking for it
// gives the session the groups claim, which a mapping turns into roles;
// not asking leaves the person with no group and so no role.
func TestTheGroupsScopeGivesThePersonTheirRoles(t *testing.T) {
	m, err := role.NewMapping([]role.Grant{{Group: "operators", Roles: []role.Role{role.Viewer}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		scope      string
		wantGroups []string
	}{
		"asked for":     {"groups", []string{"operators"}},
		"not asked for": {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			ta := newTestAuthAsking(t, tc.scope)
			sc := ta.signIn()
			s, err := ta.store.Session(t.Context(), storeKey(sc.Value))
			if err != nil {
				t.Fatalf("no session is stored under the cookie: %v", err)
			}
			if !slices.Equal(s.Groups, tc.wantGroups) {
				t.Fatalf("the session's groups = %v, want %v", s.Groups, tc.wantGroups)
			}
			id := m.Identity(s.Email, s.Groups)
			if got, want := id.Has(role.Viewer), tc.wantGroups != nil; got != want {
				t.Errorf("the person is a viewer: %v, want %v", got, want)
			}
		})
	}
}

// The groups scope is one scope token (RFC 6749, section 3.3): a second
// scope or a character outside the token's is refused, so the setting asks
// for exactly the one scope it names.
func TestNewRefusesABadGroupsScope(t *testing.T) {
	for _, scope := range []string{"groups email", "groups\t", `gr"oups`, `gr\oups`, "grüppen", "openid"} {
		t.Run(scope, func(t *testing.T) {
			_, err := New(t.Context(), Config{
				Issuer: "https://id.example.test", ClientID: testClientID, ClientSecret: testClientSecret,
				PublicURL: testPublicURL, GroupsScope: scope,
			})
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "groups scope") {
				t.Errorf("New() error = %v, want ErrConfig naming the groups scope", err)
			}
		})
	}
}
