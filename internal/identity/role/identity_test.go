package role

import (
	"slices"
	"testing"
)

func TestNewIdentityDropsWhatIsNotARole(t *testing.T) {
	id := NewIdentity("x", 0, Viewer, Role(0), Role(99), Viewer)
	if got := id.Roles(); !slices.Equal(got, []Role{Viewer}) {
		t.Errorf("Roles() = %v, want [viewer]", got)
	}
	if id := NewIdentity("x", Level(9), Operator); id.MaxLevel() != 0 {
		t.Errorf("an invalid level was kept: %v", id.MaxLevel())
	}
	if id := NewIdentity("x", LevelC, Viewer); id.MaxLevel() != 0 {
		t.Errorf("a level was kept without the operator role: %v", id.MaxLevel())
	}
}

// TestAllows is the table of every permission against every role, alone and
// in the combinations that matter.
func TestAllows(t *testing.T) {
	const (
		pub = 1 << iota
		read
		answer
		manage
		audit
	)
	perms := []struct {
		p   Permission
		bit int
	}{{Public, pub}, {Read, read}, {Answer, answer}, {Manage, manage}, {Audit, audit}}
	tests := []struct {
		name string
		id   Identity
		want int
	}{
		{"no role", NewIdentity("x", 0), pub},
		{"viewer", NewIdentity("x", 0, Viewer), pub | read},
		{"operator up to A", NewIdentity("x", LevelA, Operator), pub | read | answer},
		{"operator up to D", NewIdentity("x", LevelD, Operator), pub | read | answer},
		{"operator with no level", NewIdentity("x", 0, Operator), pub | read},
		{"admin", NewIdentity("x", 0, Admin), pub | read | manage},
		{"auditor", NewIdentity("x", 0, Auditor), pub | audit},
		{"admin and operator", NewIdentity("x", LevelD, Admin, Operator), pub | read | manage},
		{"admin, operator and viewer", NewIdentity("x", LevelD, Viewer, Operator, Admin), pub | read | manage},
		{"auditor and viewer", NewIdentity("x", 0, Auditor, Viewer), pub | read | audit},
		{"local owner", LocalOwner("uid=1000"), pub | read | answer},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, p := range perms {
				want := tc.want&p.bit != 0
				if got := Allows(tc.id, p.p); got != want {
					t.Errorf("Allows(%s) = %v, want %v", p.p, got, want)
				}
			}
		})
	}
	if Allows(NewIdentity("x", LevelD, Viewer, Operator, Admin, Auditor), Permission(0)) {
		t.Error("the zero permission is allowed")
	}
	if Allows(NewIdentity("x", LevelD, Viewer, Operator, Admin, Auditor), Permission(99)) {
		t.Error("an unknown permission is allowed")
	}
}

// TestMayAnswer is the table of who may answer each level.
func TestMayAnswer(t *testing.T) {
	levels := []Level{LevelA, LevelB, LevelC, LevelD}
	tests := []struct {
		name string
		id   Identity
		// upTo is the highest level the identity may answer; 0 is none.
		upTo Level
	}{
		{"no role", NewIdentity("x", 0), 0},
		{"viewer", NewIdentity("x", 0, Viewer), 0},
		{"auditor", NewIdentity("x", 0, Auditor), 0},
		{"admin", NewIdentity("x", 0, Admin), 0},
		{"operator with no level", NewIdentity("x", 0, Operator), 0},
		{"operator up to A", NewIdentity("x", LevelA, Operator), LevelA},
		{"operator up to B", NewIdentity("x", LevelB, Operator), LevelB},
		{"operator up to C", NewIdentity("x", LevelC, Operator), LevelC},
		{"operator up to D", NewIdentity("x", LevelD, Operator), LevelD},
		{"operator and viewer", NewIdentity("x", LevelC, Viewer, Operator), LevelC},
		{"operator and auditor", NewIdentity("x", LevelB, Operator, Auditor), LevelB},
		// Admins never answer, whatever else they hold.
		{"admin and operator up to D", NewIdentity("x", LevelD, Admin, Operator), 0},
		{"every role", NewIdentity("x", LevelD, Viewer, Operator, Admin, Auditor), 0},
		{"local owner", LocalOwner("uid=1000"), LevelD},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, l := range levels {
				want := tc.upTo != 0 && l <= tc.upTo
				if got := MayAnswer(tc.id, l); got != want {
					t.Errorf("MayAnswer(%s) = %v, want %v", l, got, want)
				}
			}
			for _, l := range []Level{0, 5, -1} {
				if MayAnswer(tc.id, l) {
					t.Errorf("MayAnswer(invalid level %d) = true", l)
				}
			}
		})
	}
}

func TestIdentityInContext(t *testing.T) {
	if _, ok := FromContext(t.Context()); ok {
		t.Error("an empty context holds an identity")
	}
	want := NewIdentity("ada", LevelB, Operator)
	got, ok := FromContext(NewContext(t.Context(), want))
	if !ok || got.Name != "ada" || !got.Has(Operator) || got.MaxLevel() != LevelB {
		t.Errorf("FromContext = (%+v, %v), want %+v", got, ok, want)
	}
}

func TestRolesAreCopied(t *testing.T) {
	id := NewIdentity("x", 0, Viewer, Auditor)
	r := id.Roles()
	r[0] = Admin
	if id.Has(Admin) {
		t.Error("changing Roles() gave the identity a role")
	}
}

// TestAllowsEvents: the event stream is reading, of the broker's state or
// of its log, so every role but none opens it.
func TestAllowsEvents(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   Identity
		want bool
	}{
		{"no role", NewIdentity("x", 0), false},
		{"viewer", NewIdentity("x", 0, Viewer), true},
		{"operator", NewIdentity("x", LevelB, Operator), true},
		{"operator with no level", NewIdentity("x", 0, Operator), true},
		{"admin", NewIdentity("x", 0, Admin), true},
		{"auditor", NewIdentity("x", 0, Auditor), true},
		{"local owner", LocalOwner("uid=1000"), true},
	} {
		if got := Allows(tc.id, Events); got != tc.want {
			t.Errorf("%s: Allows(events) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if Events.String() != "events" {
		t.Errorf("Events.String() = %q", Events.String())
	}
}
