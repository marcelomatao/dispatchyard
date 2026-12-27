package role

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// maxGroup bounds a group name.
const maxGroup = 256

// ErrInvalidMapping is returned for grants NewMapping refuses.
var ErrInvalidMapping = errors.New("role: invalid group mapping")

// Grant gives the people in one sign-in group their roles.
type Grant struct {
	// Group is the group's name in the sign-in provider's groups claim,
	// matched exactly, case included.
	Group string
	// Roles are the roles the group's members hold.
	Roles []Role
	// MaxLevel is the highest blocker level the group's members may answer
	// as operators. It is required with the Operator role and refused
	// without it.
	MaxLevel Level
	// Customers are the ids of the customers the roles are held for, one or
	// more. Nil means every customer, and what belongs to none, such as
	// creating one.
	Customers []string
}

// Mapping turns a signed-in person's groups into their roles. The zero
// Mapping grants no role to anyone.
type Mapping struct {
	byGroup map[string]Grant
}

// NewMapping checks every grant and returns the mapping, or, when any grant
// is wrong, an error wrapping ErrInvalidMapping that lists every problem and
// the zero Mapping: a mapping is used whole or not at all. Each group is
// named once, by printable text of at most 256 bytes with no surrounding
// white space, with at least one role, each role once; an operator group has
// a valid MaxLevel and no other group has one; and no group is both admin
// and operator, since admins never answer. The customers it names are named
// once each, and a list of them that is not nil names at least one.
func NewMapping(grants []Grant) (Mapping, error) {
	if len(grants) == 0 {
		return Mapping{}, fmt.Errorf("%w: it maps no groups", ErrInvalidMapping)
	}
	var problems []error
	byGroup := make(map[string]Grant, len(grants))
	for i, g := range grants {
		where := fmt.Sprintf("group %d", i+1)
		for _, msg := range checkGrant(g) {
			problems = append(problems, fmt.Errorf("%w: %s: %s", ErrInvalidMapping, where, msg))
		}
		if _, dup := byGroup[g.Group]; dup && g.Group != "" {
			problems = append(problems,
				fmt.Errorf("%w: %s: %q is already mapped", ErrInvalidMapping, where, g.Group))
		}
		g.Roles, g.Customers = slices.Clone(g.Roles), slices.Clone(g.Customers)
		byGroup[g.Group] = g
	}
	if len(problems) > 0 {
		return Mapping{}, errors.Join(problems...)
	}
	return Mapping{byGroup: byGroup}, nil
}

// Identity returns the identity called name of a person in groups: every
// role any of their mapped groups gives, and as the highest level they may
// answer the highest any of their operator groups gives. What a group gives
// for some customers counts for those alone (see For). Groups the mapping does
// not name give nothing.
func (m Mapping) Identity(name string, groups []string) Identity {
	var roles []Role
	var maxLevel Level
	some := scopes{}
	for _, group := range groups {
		g, ok := m.byGroup[group]
		if !ok {
			continue
		}
		if g.Customers == nil {
			roles = append(roles, g.Roles...)
			maxLevel = max(maxLevel, g.MaxLevel)
		}
		for _, c := range g.Customers {
			s := some[c]
			some[c] = scope{roles: append(s.roles, g.Roles...), maxLevel: max(s.maxLevel, g.MaxLevel)}
		}
	}
	id := NewIdentity(name, maxLevel, roles...)
	if len(some) > 0 {
		id.scoped = &some
	}
	return id
}

// checkGrant says what is wrong with g, one message per problem.
func checkGrant(g Grant) []string {
	var msgs []string
	switch {
	case g.Group == "":
		msgs = append(msgs, "the group is not set")
	case len(g.Group) > maxGroup:
		msgs = append(msgs, fmt.Sprintf("the group is over %d bytes", maxGroup))
	case strings.TrimSpace(g.Group) != g.Group:
		msgs = append(msgs, "the group has white space around it")
	case strings.ContainsFunc(g.Group, func(r rune) bool { return !unicode.IsPrint(r) }):
		msgs = append(msgs, "the group holds a character that does not print")
	}
	if len(g.Roles) == 0 {
		msgs = append(msgs, "no role is given")
	}
	if g.Customers != nil && len(g.Customers) == 0 {
		msgs = append(msgs, "its customers name none")
	}
	named := make(map[string]bool, len(g.Customers))
	for _, c := range g.Customers {
		if c == "" || named[c] {
			msgs = append(msgs, fmt.Sprintf("customer %q is empty or named twice", c))
		}
		named[c] = true
	}
	seen := make(map[Role]bool, len(g.Roles))
	for _, r := range g.Roles {
		switch {
		case !r.valid():
			msgs = append(msgs, fmt.Sprintf("unknown role %d", int(r)))
		case seen[r]:
			msgs = append(msgs, fmt.Sprintf("it gives %s twice", r))
		}
		seen[r] = true
	}
	switch {
	case seen[Operator] && !g.MaxLevel.Valid():
		msgs = append(msgs, "the operator needs max_level, the highest level they answer: A, B, C or D")
	case !seen[Operator] && g.MaxLevel != 0:
		msgs = append(msgs, "max_level is only for the operator role")
	}
	if seen[Admin] && seen[Operator] {
		msgs = append(msgs, "it gives both admin and operator, but admins never answer: "+
			"give the two roles to separate groups")
	}
	return msgs
}
