package role

import (
	"context"
	"fmt"
)

// Identity is who is calling and the roles they hold, for every customer. A
// person may hold more for some customers: For narrows an identity to one
// customer, with those. Build one with NewIdentity, LocalOwner or a Mapping.
// The zero Identity holds no role.
type Identity struct {
	// Name says who it is in logs and on pages: an email, a subject or a
	// local user id. It grants nothing.
	Name string

	roles    uint8 // bit r set for each role r held
	maxLevel Level // the highest level an operator may answer; 0 otherwise
	signIn   SignIn
	scoped   *scopes // what they hold for some customers; nil for none
	within   string  // the customer For narrowed it to
}

// NewIdentity returns the identity called name holding roles. maxLevel is
// the highest level they may answer as an operator; it is kept only with the
// Operator role and when it is valid. Values that are not roles are dropped,
// so they grant nothing.
func NewIdentity(name string, maxLevel Level, roles ...Role) Identity {
	id := Identity{Name: name}
	for _, r := range roles {
		if r.valid() {
			id.roles |= 1 << r
		}
	}
	if id.Has(Operator) && maxLevel.Valid() {
		id.maxLevel = maxLevel
	}
	return id
}

// LocalOwner is the identity of the account that owns a local-mode broker,
// as its socket checked: the operator of a single-user install, who may
// answer every level. It is not an admin, since admins never answer; local
// mode is set up from its settings files rather than through admin calls.
func LocalOwner(name string) Identity {
	return NewIdentity(name, LevelD, Operator)
}

// Has reports whether the identity holds r.
func (id Identity) Has(r Role) bool { return r.valid() && id.roles&(1<<r) != 0 }

// Roles returns the roles the identity holds, in the order of the constants.
func (id Identity) Roles() []Role {
	var out []Role
	for r := Viewer; r <= Auditor; r++ {
		if id.Has(r) {
			out = append(out, r)
		}
	}
	return out
}

// MaxLevel returns the highest level the identity was given as an operator,
// or 0. Whether they may answer at all is MayAnswer's decision.
func (id Identity) MaxLevel() Level { return id.maxLevel }

// Permission is what a call or a page needs. Every call and page declares
// one; there is no default.
type Permission int

// The permissions.
const (
	// Public needs no sign-in: liveness checks and the sign-in routes.
	Public Permission = iota + 1
	// Read is reading the board and the broker's state: viewers, operators
	// and admins.
	Read
	// Answer is answering a blocker: an operator who is not an admin. The
	// blocker's own level is checked with MayAnswer.
	Answer
	// Manage is changing settings, agents, delegations and customers:
	// admins.
	Manage
	// Audit is reading the event log and the audit views: auditors.
	Audit
	// Events is following the stream of the log's events, which is reading
	// both the broker's state and its log: anyone Read or Audit allows.
	Events
)

var permissionNames = [...]string{
	Public: "public", Read: "read", Answer: "answer", Manage: "manage", Audit: "audit", Events: "events",
}

// String returns the permission's name.
func (p Permission) String() string {
	if p < Public || p > Events {
		return fmt.Sprintf("Permission(%d)", int(p))
	}
	return permissionNames[p]
}

// Allows reports whether id may do what p covers. An unknown permission is
// never allowed.
func Allows(id Identity, p Permission) bool {
	switch p {
	case Public:
		return true
	case Read:
		return id.Has(Viewer) || id.Has(Operator) || id.Has(Admin)
	case Answer:
		return id.Has(Operator) && !id.Has(Admin) && id.maxLevel.Valid()
	case Manage:
		return id.Has(Admin)
	case Audit:
		return id.Has(Auditor)
	case Events:
		return Allows(id, Read) || Allows(id, Audit)
	}
	return false
}

// MayAnswer reports whether id may answer a blocker of level l: only an
// operator who is not an admin, and only up to the highest level they were
// given. It decides by role alone; the limits fixed in code for each level
// (who, person or agent, may answer it) are checked beside it.
func MayAnswer(id Identity, l Level) bool {
	return Allows(id, Answer) && l.Valid() && l <= id.maxLevel
}

// identityKey is the context key of the caller's Identity.
type identityKey struct{}

// NewContext returns ctx holding id, the identity of the caller a request
// runs for.
func NewContext(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// FromContext returns the identity NewContext put in ctx, and whether there
// is one.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}
