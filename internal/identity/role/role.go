// Package role decides what a person may do on the admin API and the board:
// the roles viewer, operator, admin and auditor, the highest blocker level an
// operator may answer, and the permission each call or page needs. It knows
// no transport: the gRPC interceptor and the board's middleware ask it.
//
// The rules:
//
//   - A viewer reads the board and the broker's state.
//   - An operator reads, and answers blockers up to the highest level they
//     were given, A to D.
//   - An admin reads and manages settings, agents, delegations and customers,
//     and never answers a blocker, whatever other role they also hold.
//   - An auditor reads the event log and the audit views, and nothing else.
//   - Every role may follow the stream of the log's events, since each
//     reads either the broker's state or its log.
//
// A person may hold several roles; they may do what any of them allows,
// except that holding admin takes answering away.
package role

import (
	"errors"
	"fmt"
)

// ErrUnknown is returned for a role or level name that is not one.
var ErrUnknown = errors.New("role: unknown name")

// Role is one of the four roles. The zero Role is no role.
type Role int

// The roles.
const (
	Viewer Role = iota + 1
	Operator
	Admin
	Auditor
)

var roleNames = [...]string{Viewer: "viewer", Operator: "operator", Admin: "admin", Auditor: "auditor"}

func (r Role) valid() bool { return r >= Viewer && r <= Auditor }

// String returns the role's name, as ParseRole reads it.
func (r Role) String() string {
	if !r.valid() {
		return fmt.Sprintf("Role(%d)", int(r))
	}
	return roleNames[r]
}

// ParseRole returns the role named s: "viewer", "operator", "admin" or
// "auditor", in lower case.
func ParseRole(s string) (Role, error) {
	for r := Viewer; r <= Auditor; r++ {
		if roleNames[r] == s {
			return r, nil
		}
	}
	return 0, fmt.Errorf("%w: role %q; the roles are viewer, operator, admin and auditor", ErrUnknown, s)
}

// Level is a blocker's level, from A, which a rule may answer, to D, which
// only a person may answer. Levels are ordered: LevelA < LevelD. The zero
// Level is no level.
type Level int

// The levels.
const (
	LevelA Level = iota + 1
	LevelB
	LevelC
	LevelD
)

// Valid reports whether l is one of LevelA to LevelD.
func (l Level) Valid() bool { return l >= LevelA && l <= LevelD }

// String returns the level's letter, as ParseLevel reads it.
func (l Level) String() string {
	if !l.Valid() {
		return fmt.Sprintf("Level(%d)", int(l))
	}
	return levelNames[l]
}

var levelNames = [...]string{LevelA: "A", LevelB: "B", LevelC: "C", LevelD: "D"}

// ParseLevel returns the level named s: "A", "B", "C" or "D".
func ParseLevel(s string) (Level, error) {
	for l := LevelA; l <= LevelD; l++ {
		if l.String() == s {
			return l, nil
		}
	}
	return 0, fmt.Errorf("%w: level %q; the levels are A, B, C and D", ErrUnknown, s)
}
