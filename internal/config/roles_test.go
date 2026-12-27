package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

func TestLoadRolesAccepts(t *testing.T) {
	file := `{"groups": [
		{"group": "dy-viewers", "roles": ["viewer"]},
		{"group": "dy-operators", "roles": ["operator"], "max_level": "C"},
		{"group": "dy-admins", "roles": ["admin"]},
		{"group": "dy-auditors", "roles": ["auditor", "viewer"]}
	]}`
	m, err := LoadRoles(writeFile(t, file))
	if err != nil {
		t.Fatalf("LoadRoles() error = %v", err)
	}
	tests := []struct {
		groups []string
		roles  []role.Role
		max    role.Level
	}{
		{groups: []string{"dy-viewers"}, roles: []role.Role{role.Viewer}},
		{groups: []string{"dy-operators"}, roles: []role.Role{role.Operator}, max: role.LevelC},
		{groups: []string{"dy-admins"}, roles: []role.Role{role.Admin}},
		{groups: []string{"dy-auditors"}, roles: []role.Role{role.Viewer, role.Auditor}},
		{groups: []string{"someone-else"}},
	}
	for _, tc := range tests {
		id := m.Identity("ada", tc.groups)
		if !slices.Equal(id.Roles(), tc.roles) || id.MaxLevel() != tc.max {
			t.Errorf("groups %v: roles %v up to %v, want %v up to %v",
				tc.groups, id.Roles(), id.MaxLevel(), tc.roles, tc.max)
		}
	}
}

// "customers" makes an entry's roles count for those customers alone, and
// names one or more when it is given.
func TestLoadRolesOfSomeCustomers(t *testing.T) {
	m, err := LoadRoles(writeFile(t, `{"groups": [{"group": "acme-people", "roles": ["viewer"], "customers": ["acme", "globex"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	id := m.Identity("ada", []string{"acme-people"})
	for c, want := range map[string]int{"": 0, "acme": 1, "globex": 1, "initech": 0} {
		if got := id.For(c).Roles(); len(got) != want {
			t.Errorf("for %q: %v, want %d roles", c, got, want)
		}
	}
	for name, customers := range map[string]string{
		"an empty list": `[]`, "null": `null`, "an empty id": `[""]`, "a space": `["acme "]`, "not a list": `"acme"`, "a number": `[1]`,
		"a list, then null": `["acme"], "customers": null`, "null, then a list": `null, "customers": ["acme"]`,
		"a list, then an empty one": `["acme"], "customers": []`,
	} {
		if _, err := LoadRoles(writeFile(t, `{"groups": [{"group": "g", "roles": ["viewer"], "customers": `+customers+`}]}`)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	for _, c := range []string{"*", "Acme", "acme,globex", "_customers"} {
		_, err := LoadRoles(writeFile(t, `{"groups": [{"group": "g", "roles": ["viewer"], "customers": ["acme", "`+c+`"]}]}`))
		if want := fmt.Sprintf("group 1: customers: id 2 %q is not a customer's id", c); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want ErrInvalid with %q", c, err, want)
		}
	}
}

func TestLoadRolesRefuses(t *testing.T) {
	const ok = `{"group": "ops", "roles": ["operator"], "max_level": "B"}`
	tests := []struct {
		name    string
		file    string
		wantMsg []string
	}{
		{name: "not JSON", file: `groups = []`, wantMsg: []string{"roles_file"}},
		{name: "no groups", file: `{"groups": []}`, wantMsg: []string{"no groups"}},
		{name: "no groups key", file: `{}`, wantMsg: []string{"no groups"}},
		{name: "unknown top-level key", file: `{"groups": [` + ok + `], "extra": 1}`, wantMsg: []string{`"extra"`}},
		{name: "top-level key in the wrong case", file: `{"Groups": [` + ok + `]}`, wantMsg: []string{`"Groups"`}},
		{
			name: "unknown group key", file: `{"groups": [{"group": "ops", "roles": ["viewer"], "level": "B"}]}`,
			wantMsg: []string{"group 1", `"level"`},
		},
		{
			name: "group key in the wrong case", file: `{"groups": [{"Group": "ops", "roles": ["viewer"]}]}`,
			wantMsg: []string{"group 1", `"Group"`},
		},
		{
			name: "an unknown role", file: `{"groups": [{"group": "ops", "roles": ["owner"]}]}`,
			wantMsg: []string{"group 1", `"owner"`},
		},
		{
			name: "a role in the wrong case", file: `{"groups": [{"group": "ops", "roles": ["Admin"]}]}`,
			wantMsg: []string{"group 1", `"Admin"`},
		},
		{
			name: "an unknown level", file: `{"groups": [{"group": "ops", "roles": ["operator"], "max_level": "E"}]}`,
			wantMsg: []string{"group 1", `"E"`},
		},
		{
			name: "a level in lower case", file: `{"groups": [{"group": "ops", "roles": ["operator"], "max_level": "c"}]}`,
			wantMsg: []string{"group 1", `"c"`},
		},
		{
			name: "an operator with no level", file: `{"groups": [{"group": "ops", "roles": ["operator"]}]}`,
			wantMsg: []string{"group 1", "max_level"},
		},
		{
			name: "a level without operator", file: `{"groups": [{"group": "ops", "roles": ["viewer"], "max_level": "A"}]}`,
			wantMsg: []string{"group 1", "only for the operator"},
		},
		{
			name:    "admin and operator in one group",
			file:    `{"groups": [{"group": "ops", "roles": ["admin", "operator"], "max_level": "D"}]}`,
			wantMsg: []string{"admins never answer"},
		},
		{
			name:    "a group twice",
			file:    `{"groups": [` + ok + `, {"group": "ops", "roles": ["viewer"]}]}`,
			wantMsg: []string{"group 2", "already mapped"},
		},
		{
			name:    "one bad group among good ones",
			file:    `{"groups": [` + ok + `, {"group": "x", "roles": ["root"]}]}`,
			wantMsg: []string{"group 2", `"root"`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := LoadRoles(writeFile(t, tc.file))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("LoadRoles() error = %v, want ErrInvalid", err)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
			if id := m.Identity("x", []string{"ops"}); len(id.Roles()) != 0 {
				t.Errorf("a refused file granted %v", id.Roles())
			}
		})
	}
}

func TestLoadRolesWithNoFile(t *testing.T) {
	if _, err := LoadRoles(t.TempDir() + "/missing.json"); err == nil {
		t.Error("LoadRoles of a missing file = nil error")
	}
}

func TestValidateRolesFile(t *testing.T) {
	err := with(goodCluster(), func(s *Settings) { s.RolesFile = "" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "roles_file is not set") {
		t.Errorf("cluster without roles_file: Validate() = %v, want roles_file is not set", err)
	}
	err = with(goodLocal(), func(s *Settings) { s.RolesFile = "/etc/dy/roles.json" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "roles_file has no effect in local mode") {
		t.Errorf("local with roles_file: Validate() = %v, want no effect in local mode", err)
	}
}
