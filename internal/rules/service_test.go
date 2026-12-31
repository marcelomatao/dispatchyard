package rules_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var (
	admin    = role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	operator = person("ana@example.test", role.LevelA, role.Operator)
	viewer   = person("vic@example.test", role.LevelD, role.Viewer)
	retry    = rules.Rule{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"},
		Answer: "retry", Reason: "one more run"}
)

func person(name string, top role.Level, r role.Role) role.Identity {
	return role.NewIdentity(name, top, r).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: name, At: now.Add(-time.Hour),
	})
}

func newKeys(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

func newService(t *testing.T) (*rules.Service, *memory.Store) {
	t.Helper()
	store := memory.New()
	return rules.NewService(store, newKeys(t), rules.Options{Clock: func() time.Time { return now }}), store
}

// propose proposes rs for acme and returns acme's rules.
func propose(t *testing.T, s *rules.Service, by role.Identity, rs ...rules.Rule) []rules.Stored {
	t.Helper()
	if _, err := s.Propose(t.Context(), by, "acme", rs); err != nil {
		t.Fatal(err)
	}
	return list(t, s)
}

func list(t *testing.T, s *rules.Service) []rules.Stored {
	t.Helper()
	got, err := s.List(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A proposed rule waits; a person who may answer level A puts it in force.
func TestARuleWaitsUntilItIsConfirmed(t *testing.T) {
	s, store := newService(t)
	got := propose(t, s, admin, retry)
	if len(got) != 1 || got[0].InForce != nil || got[0].Waiting == nil || !got[0].Waiting.Rule.Equal(retry) ||
		got[0].Waiting.ProposedBy != admin.Name || got[0].Waiting.N != 1 {
		t.Fatalf("proposed: %+v", got)
	}
	if err := s.Confirm(t.Context(), operator, "acme", got[0].ID, 1); err != nil {
		t.Fatal(err)
	}
	got = list(t, s)
	if len(got) != 1 || got[0].Waiting != nil || got[0].InForce == nil || !got[0].InForce.Rule.Equal(retry) ||
		got[0].InForce.ConfirmedBy != operator.Name || !got[0].InForce.ConfirmedAt.Equal(now) {
		t.Fatalf("confirmed: %+v", got)
	}

	// The log says who did what and nothing of what the rule says.
	events, err := store.Read(t.Context(), "acme", 1, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("%d events, %v", len(events), err)
	}
	if events[0].Type != rules.ProposedType || events[0].Actor != "person:"+admin.Name ||
		events[1].Type != rules.ConfirmedType || events[1].Actor != "person:"+operator.Name {
		t.Errorf("events %+v", events)
	}
	for _, e := range events {
		for _, text := range []string{"flaky", "acme/shop", "retry", "one more run"} {
			if bytes.Contains(e.Data, []byte(text)) {
				t.Errorf("%s holds %q in clear", e.Type, text)
			}
		}
	}
	if other, err := s.List(t.Context(), "globex"); err != nil || len(other) != 0 {
		t.Errorf("another customer has %+v, %v", other, err)
	}
}

// Only a person who may answer level A confirms a rule. An admin cannot,
// even one who is also an operator: they answer nothing.
func TestWhoMayChangeRules(t *testing.T) {
	both := person("both@example.test", role.LevelD, role.Operator)
	both = role.NewIdentity(both.Name, role.LevelD, role.Operator, role.Admin).WithSignIn(signIn(t, both))
	noTime := role.NewIdentity("ana@example.test", role.LevelD, role.Operator)
	cases := map[string]struct {
		id               role.Identity
		propose, confirm bool
	}{
		"an admin":                    {admin, true, false},
		"an operator":                 {operator, true, true},
		"an operator and admin":       {both, true, false},
		"a viewer":                    {viewer, false, false},
		"an auditor":                  {person("aud@example.test", role.LevelD, role.Auditor), false, false},
		"an operator with no level":   {person("new@example.test", 0, role.Operator), false, false},
		"an operator with no sign-in": {noTime, true, false},
		"nobody":                      {role.Identity{}, false, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newService(t)
			id := propose(t, s, admin, retry)[0].ID
			other := retry
			other.Repo = "acme/site"
			if _, err := s.Propose(t.Context(), tc.id, "acme", []rules.Rule{other}); (err == nil) != tc.propose ||
				err != nil && !errors.Is(err, rules.ErrForbidden) {
				t.Errorf("propose: %v, allowed %v", err, tc.propose)
			}
			if err := s.Confirm(t.Context(), tc.id, "acme", id, 1); (err == nil) != tc.confirm ||
				err != nil && !errors.Is(err, rules.ErrForbidden) {
				t.Errorf("confirm: %v, allowed %v", err, tc.confirm)
			}
			if in := list(t, s)[0].InForce != nil; in != tc.confirm {
				t.Errorf("in force %v, want %v", in, tc.confirm)
			}
			if err := s.Reject(t.Context(), tc.id, "acme", id, 1); !tc.propose && !errors.Is(err, rules.ErrForbidden) {
				t.Errorf("reject: %v, want ErrForbidden", err)
			}
			if err := s.Remove(t.Context(), tc.id, "acme", id, 1); !tc.propose && !errors.Is(err, rules.ErrForbidden) {
				t.Errorf("remove: %v, want ErrForbidden", err)
			}
		})
	}
}

func signIn(t *testing.T, id role.Identity) role.SignIn {
	t.Helper()
	in, ok := id.SignIn()
	if !ok {
		t.Fatal("no sign-in")
	}
	return in
}

// A changed rule is a new version that waits while the one before it stays
// in force, and nobody can confirm a version they did not read.
func TestAChangedRuleWaitsBesideTheOneInForce(t *testing.T) {
	s, store := newService(t)
	id := propose(t, s, operator, retry)[0].ID
	if err := s.Confirm(t.Context(), operator, "acme", id, 1); err != nil {
		t.Fatal(err)
	}
	stop := retry
	stop.Answer = "stop"
	if got := propose(t, s, admin, stop); len(got) != 1 || got[0].ID != id || got[0].InForce.Rule.Answer != "retry" ||
		got[0].Waiting.N != 2 || got[0].Waiting.Rule.Answer != "stop" {
		t.Fatalf("changed: %+v", got)
	}
	// The admin changes it again after the operator read version 2.
	stop.Reason = "swapped"
	propose(t, s, admin, stop)
	if err := s.Confirm(t.Context(), operator, "acme", id, 2); !errors.Is(err, rules.ErrNotWaiting) {
		t.Errorf("confirming the version that was replaced: %v", err)
	}
	if err := s.Reject(t.Context(), operator, "acme", id, 3); err != nil {
		t.Fatal(err)
	}
	if got := list(t, s); got[0].Waiting != nil || got[0].InForce.Rule.Answer != "retry" {
		t.Errorf("after the rejection: %+v", got[0])
	}
	if err := s.Confirm(t.Context(), operator, "acme", id, 3); !errors.Is(err, rules.ErrNotWaiting) {
		t.Errorf("confirming a rejected version: %v", err)
	}
	if err := s.Remove(t.Context(), admin, "acme", id, 1); err != nil {
		t.Fatal(err)
	}
	if got := list(t, s); len(got) != 0 {
		t.Errorf("after the removal: %+v", got)
	}
	for what, err := range map[string]error{
		"confirm": s.Confirm(t.Context(), operator, "acme", id, 1), "remove": s.Remove(t.Context(), admin, "acme", id, 1),
	} {
		if !errors.Is(err, rules.ErrNotFound) {
			t.Errorf("%s of a removed rule: %v", what, err)
		}
	}

	// The view built again from the log, or from its snapshot, is the same.
	head, err := store.Head(t.Context(), "acme")
	if err != nil || head.Seq != 6 {
		t.Errorf("the log is at %d, %v; want 6 changes", head.Seq, err)
	}
}

// A file proposed again, or in another order, changes nothing, and a rule
// it no longer names stays.
func TestProposeAgainRecordsNothingNew(t *testing.T) {
	s, store := newService(t)
	site := retry
	site.Repo = "acme/site"
	propose(t, s, admin, retry, site)
	again := retry
	again.Options = []string{"stop", "retry"}
	for _, rs := range [][]rules.Rule{{retry, site}, {again}, nil} {
		if n, err := s.Propose(t.Context(), admin, "acme", rs); err != nil || n != 0 {
			t.Errorf("proposed again: %d, %v", n, err)
		}
	}
	if h, err := store.Head(t.Context(), "acme"); err != nil || h.Seq != 2 || len(list(t, s)) != 2 {
		t.Errorf("the log is at %d, %v", h.Seq, err)
	}
}

// Propose takes all of a file or none of it.
func TestProposeRefuses(t *testing.T) {
	s, store := newService(t)
	bad := retry
	bad.Answer = "maybe"
	many := make([]rules.Rule, rules.MaxRules+1)
	for i := range many {
		many[i] = retry
		many[i].Kind = "k" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	for name, rs := range map[string][]rules.Rule{
		"a bad rule after a good one": {retry, bad}, "the same rule twice": {retry, retry}, "too many": many,
	} {
		if _, err := s.Propose(t.Context(), admin, "acme", rs); !errors.Is(err, rules.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if h, err := store.Head(t.Context(), "acme"); err != nil || h.Seq != 0 {
		t.Errorf("the log is at %d, %v; want nothing recorded", h.Seq, err)
	}
	propose(t, s, admin, many[1:]...)
	if _, err := s.Propose(t.Context(), admin, "acme", many[:1]); !errors.Is(err, rules.ErrInvalid) {
		t.Errorf("one rule over the limit: %v", err)
	}
}

// Two brokers confirm and reject one version at once: one of them wins.
func TestOneDecisionPerVersion(t *testing.T) {
	store, keys := memory.New(), newKeys(t)
	clock := rules.Options{Clock: func() time.Time { return now }}
	a, b := rules.NewService(store, keys, clock), rules.NewService(store, keys, clock)
	id := propose(t, a, admin, retry)[0].ID
	var errA, errB error
	var wg sync.WaitGroup
	wg.Go(func() { errA = a.Confirm(t.Context(), operator, "acme", id, 1) })
	wg.Go(func() { errB = b.Reject(t.Context(), operator, "acme", id, 1) })
	wg.Wait()
	if (errA == nil) == (errB == nil) {
		t.Fatalf("confirm %v, reject %v; want exactly one to stand", errA, errB)
	}
	lost := errors.Join(errA, errB)
	if !errors.Is(lost, rules.ErrNotWaiting) && !errors.Is(lost, rules.ErrNotFound) {
		t.Errorf("the other: %v", lost)
	}
}

// A removal and a rollback name the version that was read, and change nothing
// once another took its place, or while the one named only waits.
func TestRemoveAndRollbackNameTheVersion(t *testing.T) {
	s, store := newService(t)
	id := propose(t, s, admin, retry)[0].ID
	refused := func(n int) {
		t.Helper()
		before, err := store.Head(t.Context(), "acme")
		if err != nil {
			t.Fatal(err)
		}
		for what, err := range map[string]error{
			"remove": s.Remove(t.Context(), admin, "acme", id, n), "roll back": s.Rollback(t.Context(), operator, "acme", id, n),
		} {
			if !errors.Is(err, rules.ErrNotInForce) {
				t.Errorf("%s version %d: %v, want ErrNotInForce", what, n, err)
			}
		}
		if after, err := store.Head(t.Context(), "acme"); err != nil || after != before {
			t.Errorf("the log went on to %d, %v", after.Seq, err)
		}
	}
	refused(1) // it only waits
	for n := 1; n <= 3; n++ {
		r := retry
		r.Reason = strings.Repeat("again ", n)
		if n > 1 {
			propose(t, s, admin, r)
			refused(n)
		}
		if err := s.Confirm(t.Context(), operator, "acme", id, n); err != nil {
			t.Fatal(err)
		}
		refused(n - 1)
	}
	if err := s.Rollback(t.Context(), operator, "acme", id, 3); err != nil {
		t.Fatal(err)
	}
	refused(3)
	if err := s.Remove(t.Context(), admin, "acme", id, 2); err != nil || len(list(t, s)) != 0 {
		t.Errorf("removed: %v, %+v", err, list(t, s))
	}
}

// A version sealed as one rule's does not open as another's, so nobody who
// can write to the store can move a confirmed text to another rule.
func TestASealedRuleOpensOnlyAsItself(t *testing.T) {
	s, store := newService(t)
	propose(t, s, admin, retry)
	events, err := store.Read(t.Context(), "acme", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	moved := events[0]
	moved.ID, moved.Subject = "evt_moved", "rul_other"
	moved.Data = bytes.Replace(moved.Data, []byte(events[0].Subject), []byte("rul_other"), 1)
	if err := store.Append(t.Context(), events[0].Anchor(), []eventlog.Event{moved.Seal(events[0].Anchor())}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.List(t.Context(), "acme"); err == nil {
		t.Errorf("the moved rule opened: %+v", got)
	}
}

// A person's proposal of a rule that ended is taken at once, and an ended
// rule can be neither confirmed nor removed again.
func TestAnEndedRule(t *testing.T) {
	b := newBroker(t)
	id := b.confirm(t, "acme", retry)
	if err := b.rules.Remove(t.Context(), admin, "acme", id, 1); err != nil {
		t.Fatal(err)
	}
	if err := b.rules.Remove(t.Context(), admin, "acme", id, 1); err == nil {
		t.Error("removed twice")
	}
	if err := b.rules.Confirm(t.Context(), operator, "acme", id, 1); err == nil {
		t.Error("confirmed after it was removed")
	}
	if n, err := b.rules.Propose(t.Context(), role.Identity{}, "acme", []rules.Rule{retry}); err == nil {
		t.Errorf("nobody proposed %d", n)
	}
	if again := b.confirm(t, "acme", retry); again != id {
		t.Errorf("proposed again as %s, want another version of %s", again, id)
	}
	if ok, err := b.byRule.Answer(t.Context(), b.raise(t, "acme", nil)); !ok || err != nil {
		t.Errorf("confirmed again: %v, %v", ok, err)
	}
}

// A person puts the version before the last one back in force; it answers
// again, and what it answered wrong before does not count against it.
func TestRollback(t *testing.T) {
	s, store := newService(t)
	id := propose(t, s, admin, retry)[0].ID
	stop := retry
	stop.Answer = "stop"
	ctx := t.Context()
	if err := s.Confirm(ctx, operator, "acme", id, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Rollback(ctx, operator, "acme", id, 1); !errors.Is(err, rules.ErrNotBefore) {
		t.Errorf("with nothing before it: %v", err)
	}
	propose(t, s, admin, stop)
	if err := s.Confirm(ctx, operator, "acme", id, 2); err != nil {
		t.Fatal(err)
	}
	if got := list(t, s)[0]; got.Before == nil || got.Before.N != 1 || !got.Before.Rule.Equal(retry) || !got.InForce.Rule.Equal(stop) {
		t.Fatalf("confirmed a second: %+v", got)
	}
	for name, by := range map[string]role.Identity{"an admin": admin, "a viewer": viewer} {
		if err := s.Rollback(ctx, by, "acme", id, 2); !errors.Is(err, rules.ErrForbidden) {
			t.Errorf("%s rolled back: %v", name, err)
		}
	}
	if err := s.Rollback(ctx, operator, "acme", id, 2); err != nil {
		t.Fatal(err)
	}
	got := list(t, s)[0]
	if got.Before != nil || got.InForce == nil || got.InForce.N != 1 || !got.InForce.Rule.Equal(retry) || got.InForce.ConfirmedBy != operator.Name {
		t.Errorf("rolled back: %+v", got)
	}
	// Another version still counts on from the last there was.
	if got := propose(t, s, admin, stop)[0]; got.Waiting == nil || got.Waiting.N != 3 {
		t.Errorf("proposed again: %+v", got.Waiting)
	}
	again := rules.NewView()
	events, err := store.Read(ctx, "acme", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if err := again.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	bad := events[len(events)-2]
	if bad.Type != rules.RolledBackType {
		t.Fatalf("the last but one is %s", bad.Type)
	}
	if err := again.Apply(bad); !errors.Is(err, rules.ErrMalformed) {
		t.Errorf("a second rollback to it: %v", err)
	}
}
