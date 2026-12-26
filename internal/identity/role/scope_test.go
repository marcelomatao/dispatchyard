package role

import (
	"slices"
	"testing"
)

// scoped are grants of which some count for some customers only.
func scoped(t *testing.T) Mapping {
	t.Helper()
	m, err := NewMapping([]Grant{
		{Group: "everywhere", Roles: []Role{Viewer}},
		{Group: "acme-ops", Roles: []Role{Operator}, MaxLevel: LevelB, Customers: []string{"acme"}},
		{Group: "acme-leads", Roles: []Role{Operator}, MaxLevel: LevelD, Customers: []string{"acme"}},
		{Group: "admins", Roles: []Role{Admin}, Customers: []string{"globex", "initech"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestARoleOfSomeCustomersCountsForThoseAlone(t *testing.T) {
	m := scoped(t)
	at := SignIn{Method: SignInOIDC, Issuer: "https://id.example.test", Subject: "ana"}
	for _, tc := range []struct {
		name     string
		groups   []string
		customer string
		roles    []Role
		max      Level
	}{
		{name: "as signed in", groups: []string{"acme-ops"}},
		{name: "their customer", groups: []string{"acme-ops"}, customer: "acme", roles: []Role{Operator}, max: LevelB},
		{name: "another", groups: []string{"acme-ops"}, customer: "globex"},
		{name: "one unknown", groups: []string{"acme-ops"}, customer: "nobody"},
		{name: "in other letters", groups: []string{"acme-ops"}, customer: "ACME"},
		{name: "the higher of two", groups: []string{"acme-leads", "acme-ops"}, customer: "acme", roles: []Role{Operator}, max: LevelD},
		{name: "with what counts everywhere", groups: []string{"everywhere", "admins"}, customer: "initech", roles: []Role{Viewer, Admin}},
		{name: "what counts everywhere, elsewhere", groups: []string{"everywhere", "admins"}, customer: "acme", roles: []Role{Viewer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := m.Identity("ana", tc.groups).WithSignIn(at).For(tc.customer)
			if !slices.Equal(id.Roles(), tc.roles) || id.MaxLevel() != tc.max || id.Within() != tc.customer {
				t.Errorf("roles %v up to %v within %q, want %v up to %v within %q",
					id.Roles(), id.MaxLevel(), id.Within(), tc.roles, tc.max, tc.customer)
			}
			if got, _ := id.SignIn(); id.Name != "ana" || got != at {
				t.Errorf("narrowing lost who it is: %+v", id)
			}
		})
	}
}

// Narrowed once, an identity never widens nor moves to another customer.
func TestANarrowedIdentityStaysNarrowed(t *testing.T) {
	m := scoped(t)
	id := m.Identity("ana", []string{"everywhere", "acme-leads", "admins"}).For("acme")
	if again := id.For("acme"); again != id || id.For("") != id {
		t.Errorf("narrowed twice to acme: %+v, want %+v", again, id)
	}
	other := id.For("globex")
	if len(other.Roles()) != 0 || other.MaxLevel() != 0 || AllowsSome(other, Read) || other.Within() != "globex" {
		t.Errorf("moved to globex: %+v, want nothing held", other)
	}
	if back := other.For("acme"); AllowsSome(back, Read) {
		t.Errorf("and back: %+v, want nothing held", back)
	}
}

func TestAllowsSome(t *testing.T) {
	m := scoped(t)
	for _, tc := range []struct {
		groups []string
		p      Permission
		want   bool
	}{
		{[]string{"everywhere"}, Read, true},
		{[]string{"acme-ops"}, Read, true},
		{[]string{"acme-ops"}, Manage, false},
		{[]string{"admins"}, Manage, true},
		{nil, Read, false},
	} {
		id := m.Identity("ana", tc.groups)
		if got := AllowsSome(id, tc.p); got != tc.want {
			t.Errorf("AllowsSome(%v, %v) = %v, want %v", tc.groups, tc.p, got, tc.want)
		}
		if len(tc.groups) > 0 && tc.groups[0] != "everywhere" && Allows(id, tc.p) {
			t.Errorf("Allows(%v, %v) as signed in, before any customer is named", tc.groups, tc.p)
		}
	}
}
