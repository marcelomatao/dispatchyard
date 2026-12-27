package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// groupGrant is one entry of the roles file.
type groupGrant struct {
	Group     string       `json:"group"`
	Roles     []string     `json:"roles"`
	MaxLevel  string       `json:"max_level"`
	Customers customerList `json:"customers"`
}

// customerList is an entry's "customers". It keeps apart a key left out,
// which means every customer, and one that is given and names none.
type customerList struct {
	ids       []string
	namesNone bool
}

// UnmarshalJSON reads one "customers" key. It is called for null too, and
// for each one when the key is given twice.
func (l *customerList) UnmarshalJSON(b []byte) error {
	l.ids = nil
	if err := json.Unmarshal(b, &l.ids); err != nil {
		return err
	}
	l.namesNone = l.namesNone || len(l.ids) == 0
	return nil
}

// rolesFile is the JSON form of the roles file.
type rolesFile struct {
	Groups []groupGrant `json:"groups"`
}

// LoadRoles reads the mapping of sign-in groups to roles from the JSON file
// at path: an object with one key, "groups", that lists objects with the
// keys "group" (the name in the provider's groups claim, matched exactly),
// "roles" (any of "viewer", "operator", "admin" and "auditor") and, for an
// operator group only, "max_level" (the highest level its members answer,
// "A" to "D"). "customers", a list of customers' ids, makes the roles count
// for those alone, and may not be null or empty; without the key they count
// for every customer. Keys, roles and levels match exactly, case included,
// and anything unknown is an error. The file is used whole or not at all:
// one wrong entry refuses it (see role.NewMapping). Every error wraps
// ErrInvalid, and on error LoadRoles returns the zero Mapping, which grants
// nothing.
func LoadRoles(path string) (role.Mapping, error) {
	b, err := readSmallFile(path)
	if err != nil {
		return role.Mapping{}, err
	}
	where := "roles_file " + path
	// encoding/json matches keys without regard to case, so check every key
	// exactly first, as readFile does.
	var top map[string]json.RawMessage
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return role.Mapping{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	var p problems
	checkKeys(&p, where, top, []string{"groups"})
	if g, ok := top["groups"]; ok {
		if err := json.Unmarshal(g, &entries); err != nil {
			return role.Mapping{}, fmt.Errorf("%w: %s: groups: %w", ErrInvalid, where, err)
		}
	}
	for i, e := range entries {
		checkKeys(&p, fmt.Sprintf("%s: group %d", where, i+1), e, []string{"group", "roles", "max_level", "customers"})
	}
	if len(p) > 0 {
		return role.Mapping{}, errors.Join(p...)
	}

	var f rolesFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return role.Mapping{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	grants := make([]role.Grant, len(f.Groups))
	for i, g := range f.Groups {
		grants[i] = parseGrant(&p, fmt.Sprintf("%s: group %d", where, i+1), g)
	}
	if len(p) > 0 {
		return role.Mapping{}, errors.Join(p...)
	}
	m, err := role.NewMapping(grants)
	if err != nil {
		return role.Mapping{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	return m, nil
}

// parseGrant turns an entry's role and level names into a role.Grant,
// adding a problem for each name that is not one.
func parseGrant(p *problems, where string, g groupGrant) role.Grant {
	out := role.Grant{Group: g.Group}
	for _, name := range g.Roles {
		r, err := role.ParseRole(name)
		if err != nil {
			p.invalidf("%s: %v", where, err)
			continue
		}
		out.Roles = append(out.Roles, r)
	}
	if g.MaxLevel != "" {
		l, err := role.ParseLevel(g.MaxLevel)
		if err != nil {
			p.invalidf("%s: max_level: %v", where, err)
		}
		out.MaxLevel = l
	}
	if g.Customers.namesNone {
		p.invalidf("%s: customers names none: name some, or leave the key out for every customer", where)
	}
	out.Customers = g.Customers.ids
	for _, c := range out.Customers {
		if c != strings.TrimSpace(c) || len(c) > eventlog.MaxFieldSize {
			p.invalidf("%s: customers: %q is not a customer's id", where, c)
		}
	}
	return out
}
