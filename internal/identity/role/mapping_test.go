package role

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func goodGrants() []Grant {
	return []Grant{
		{Group: "dy-viewers", Roles: []Role{Viewer}},
		{Group: "dy-operators", Roles: []Role{Operator}, MaxLevel: LevelC},
		{Group: "dy-night", Roles: []Role{Operator}, MaxLevel: LevelD},
		{Group: "dy-admins", Roles: []Role{Admin}},
		{Group: "dy-auditors", Roles: []Role{Auditor, Viewer}},
	}
}

func TestMappingIdentity(t *testing.T) {
	m, err := NewMapping(goodGrants())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		groups    []string
		roles     []Role
		max       Level
		mayAnswer Level // highest level MayAnswer allows; 0 is none
	}{
		{name: "no groups"},
		{name: "unknown groups only", groups: []string{"staff", "DY-ADMINS"}},
		{name: "viewer", groups: []string{"dy-viewers"}, roles: []Role{Viewer}},
		{name: "operator", groups: []string{"dy-operators"}, roles: []Role{Operator}, max: LevelC, mayAnswer: LevelC},
		{
			name: "the highest level of two operator groups", groups: []string{"dy-night", "dy-operators"},
			roles: []Role{Operator}, max: LevelD, mayAnswer: LevelD,
		},
		{name: "a group with two roles", groups: []string{"dy-auditors"}, roles: []Role{Viewer, Auditor}},
		{
			name: "admin and operator still may not answer", groups: []string{"dy-operators", "dy-admins"},
			roles: []Role{Operator, Admin}, max: LevelC,
		},
		{name: "a group named twice", groups: []string{"dy-viewers", "dy-viewers"}, roles: []Role{Viewer}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id := m.Identity("ada@example.test", tc.groups)
			if id.Name != "ada@example.test" {
				t.Errorf("Name = %q", id.Name)
			}
			if !slices.Equal(id.Roles(), tc.roles) || id.MaxLevel() != tc.max {
				t.Errorf("Identity(%v) = roles %v up to %v, want %v up to %v",
					tc.groups, id.Roles(), id.MaxLevel(), tc.roles, tc.max)
			}
			for l := LevelA; l <= LevelD; l++ {
				want := tc.mayAnswer != 0 && l <= tc.mayAnswer
				if got := MayAnswer(id, l); got != want {
					t.Errorf("MayAnswer(%s) = %v, want %v", l, got, want)
				}
			}
		})
	}
}

func TestZeroMappingGrantsNothing(t *testing.T) {
	var m Mapping
	if id := m.Identity("x", []string{"dy-admins", ""}); len(id.Roles()) != 0 {
		t.Errorf("the zero Mapping granted %v", id.Roles())
	}
}

func TestNewMappingRefuses(t *testing.T) {
	long := strings.Repeat("g", 257)
	tests := []struct {
		name    string
		grants  []Grant
		wantMsg string
	}{
		{name: "no grants", grants: nil, wantMsg: "no groups"},
		{name: "an empty group", grants: []Grant{{Roles: []Role{Viewer}}}, wantMsg: "group 1: the group is not set"},
		{name: "a long group", grants: []Grant{{Group: long, Roles: []Role{Viewer}}}, wantMsg: "over 256 bytes"},
		{name: "white space", grants: []Grant{{Group: " ops", Roles: []Role{Viewer}}}, wantMsg: "white space"},
		{name: "a control character", grants: []Grant{{Group: "o\x00ps", Roles: []Role{Viewer}}}, wantMsg: "does not print"},
		{name: "no role", grants: []Grant{{Group: "ops"}}, wantMsg: "no role"},
		{name: "an unknown role", grants: []Grant{{Group: "ops", Roles: []Role{Role(7)}}}, wantMsg: "unknown role"},
		{name: "a role twice", grants: []Grant{{Group: "ops", Roles: []Role{Viewer, Viewer}}}, wantMsg: "viewer twice"},
		{
			name: "an operator with no level", grants: []Grant{{Group: "ops", Roles: []Role{Operator}}},
			wantMsg: "operator needs max_level",
		},
		{
			name: "an operator with a bad level", grants: []Grant{{Group: "ops", Roles: []Role{Operator}, MaxLevel: 5}},
			wantMsg: "operator needs max_level",
		},
		{
			name: "a level without operator", grants: []Grant{{Group: "ops", Roles: []Role{Viewer}, MaxLevel: LevelB}},
			wantMsg: "max_level is only for the operator role",
		},
		{
			name:    "admin and operator in one group",
			grants:  []Grant{{Group: "ops", Roles: []Role{Admin, Operator}, MaxLevel: LevelB}},
			wantMsg: "admins never answer",
		},
		{
			name:    "a group twice",
			grants:  []Grant{{Group: "ops", Roles: []Role{Viewer}}, {Group: "ops", Roles: []Role{Auditor}}},
			wantMsg: `group 2: "ops" is already mapped`,
		},
		{
			name:    "customers that name none",
			grants:  []Grant{{Group: "ops", Roles: []Role{Viewer}, Customers: []string{}}},
			wantMsg: "group 1: its customers name none",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := NewMapping(tc.grants)
			if !errors.Is(err, ErrInvalidMapping) {
				t.Fatalf("NewMapping error = %v, want ErrInvalidMapping", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error %q does not say %q", err, tc.wantMsg)
			}
			// Nothing of a refused mapping is kept: all or none.
			if id := m.Identity("x", []string{"ops"}); len(id.Roles()) != 0 {
				t.Errorf("a refused mapping granted %v", id.Roles())
			}
		})
	}
}

// One bad grant refuses the whole mapping, the good ones with it.
func TestNewMappingIsAllOrNone(t *testing.T) {
	grants := append(goodGrants(), Grant{Group: "bad", Roles: []Role{Operator}})
	m, err := NewMapping(grants)
	if err == nil {
		t.Fatal("a mapping with a bad grant was accepted")
	}
	if id := m.Identity("x", []string{"dy-viewers"}); len(id.Roles()) != 0 {
		t.Errorf("a refused mapping granted %v", id.Roles())
	}
}

// The mapping keeps its own copy of the grants.
func TestNewMappingCopiesTheGrants(t *testing.T) {
	grants := goodGrants()
	m, err := NewMapping(grants)
	if err != nil {
		t.Fatal(err)
	}
	grants[0].Roles[0] = Admin
	if m.Identity("x", []string{"dy-viewers"}).Has(Admin) {
		t.Error("changing the caller's grants changed the mapping")
	}
}
