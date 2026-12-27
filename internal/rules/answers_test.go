package rules_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// broker is acme's and globex's log with everything a rule's answer needs.
type broker struct {
	store    *memory.Store
	keys     *sealing.Keyring
	rules    *rules.Service
	blockers *blocker.Service
	answers  *answer.Service
	signer   *answer.Signer
	byRule   *rules.Answers
	sessions map[eventlog.CustomerID]string
	raised   int
}

func newBroker(t *testing.T) *broker { t.Helper(); return newBrokerWith(t, nil) }

// newBrokerWith is newBroker with policy plugins.
func newBrokerWith(t *testing.T, ps rules.Policies) *broker {
	t.Helper()
	clock := func() time.Time { return now }
	b := &broker{store: memory.New(), keys: newKeys(t), sessions: map[eventlog.CustomerID]string{}}
	var err error
	if b.signer, err = answer.NewSigner(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	b.rules = rules.NewService(b.store, b.keys, rules.Options{Clock: clock, Policies: ps})
	b.blockers = blocker.NewService(b.store, b.keys, blocker.Options{Clock: clock})
	b.answers = answer.NewService(b.store, b.keys, b.signer, answer.ServiceOptions{Clock: clock})
	b.byRule = rules.NewAnswers(b.rules, b.answers)
	sessions := agentsession.New(b.store, agentsession.Options{Clock: clock})
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		s, err := sessions.Register(t.Context(), agentsession.Agent{Customer: c, Name: "build-bot"}, "")
		if err != nil {
			t.Fatal(err)
		}
		b.sessions[c] = s.ID
	}
	return b
}

// confirm puts r in force for c.
func (b *broker) confirm(t *testing.T, c eventlog.CustomerID, r rules.Rule) string {
	t.Helper()
	if _, err := b.rules.Propose(t.Context(), admin, c, []rules.Rule{r}); err != nil {
		t.Fatal(err)
	}
	all, err := b.rules.List(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range all {
		if st.Waiting != nil && st.Waiting.Rule.Equal(r) {
			if err := b.rules.Confirm(t.Context(), operator, c, st.ID, st.Waiting.N); err != nil {
				t.Fatal(err)
			}
			return st.ID
		}
	}
	t.Fatal("the rule does not wait")
	return ""
}

// raise raises a blocker as c's agent and returns it as recorded.
func (b *broker) raise(t *testing.T, c eventlog.CustomerID, change func(*blocker.Input)) blocker.Blocker {
	t.Helper()
	kind, repo := retry.Kind, retry.Repo
	b.raised++ // each question is new, so none is taken for a repeat
	in := blocker.Input{SessionID: b.sessions[c], Question: fmt.Sprintf("Test %d failed once. Run it again?", b.raised), HoldsUp: "the merge",
		Options: []string{"stop", "retry"}, Level: "A", Kind: &kind, Repo: &repo}
	if change != nil {
		change(&in)
	}
	r, err := b.blockers.Raise(t.Context(), blocker.Caller{Agent: "build-bot", Customer: c}, in)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := b.answers.Blocker(t.Context(), c, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (b *broker) answered(t *testing.T, bl blocker.Blocker) (answer.Recorded, bool) {
	t.Helper()
	rec, err := b.answers.Recorded(t.Context(), bl.Customer, bl.ID)
	return rec, err == nil
}

// A blocker a rule covers gets the rule's answer, signed as the rule's and
// never as a person's.
func TestARuleAnswersItsKindOfBlocker(t *testing.T) {
	b := newBroker(t)
	id := b.confirm(t, "acme", retry)
	bl := b.raise(t, "acme", nil)
	if ok, err := b.byRule.Answer(t.Context(), bl); err != nil || !ok {
		t.Fatalf("Answer = %v, %v", ok, err)
	}
	rec, ok := b.answered(t, bl)
	a := rec.Answer
	if !ok || a.Option != "retry" || a.Text != "" || rec.Reason != retry.Reason {
		t.Fatalf("recorded %+v", rec)
	}
	want := answer.Answerer{Kind: answer.Rule, Name: "rule " + id + ", version 1", Issuer: "dispatchyard",
		Subject: id + "/1", MaxLevel: blocker.LevelA}
	if a.By != want || a.SignIn.Method != answer.ConfirmedRule || !a.SignIn.At.Equal(now) {
		t.Errorf("answered by %+v, %+v", a.By, a.SignIn)
	}
	keys, err := answer.NewKeys(b.signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(a, bl, now, keys); err != nil {
		t.Errorf("the agent's check: %v", err)
	}
	if ok, err := b.byRule.Answer(t.Context(), bl); ok || err != nil {
		t.Errorf("answered again: %v, %v", ok, err)
	}
}

// A rule never answers another kind, repository, set of options, level or
// customer, and one that only waits answers nothing.
func TestARuleAnswersNothingElse(t *testing.T) {
	b := newBroker(t)
	other := func(s string) *string { return &s }
	site := retry
	site.Repo = "acme/site"
	if _, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{site}); err != nil {
		t.Fatal(err)
	}
	b.confirm(t, "acme", retry)
	cases := map[string]blocker.Blocker{
		"another kind":            b.raise(t, "acme", func(in *blocker.Input) { in.Kind = other("retry-all") }),
		"another repository":      b.raise(t, "acme", func(in *blocker.Input) { in.Repo = other("acme/shop-2") }),
		"no kind":                 b.raise(t, "acme", func(in *blocker.Input) { in.Kind = nil }),
		"no repository":           b.raise(t, "acme", func(in *blocker.Input) { in.Repo = nil }),
		"other options":           b.raise(t, "acme", func(in *blocker.Input) { in.Options = []string{"retry", "stop", "skip the test"} }),
		"level B":                 b.raise(t, "acme", func(in *blocker.Input) { in.Level = "B" }),
		"level C":                 b.raise(t, "acme", func(in *blocker.Input) { in.Level = "C" }),
		"level D":                 b.raise(t, "acme", func(in *blocker.Input) { in.Level = "D" }),
		"another customer":        b.raise(t, "globex", nil),
		"a rule nobody confirmed": b.raise(t, "acme", func(in *blocker.Input) { in.Repo = other("acme/site") }),
	}
	for name, bl := range cases {
		if ok, err := b.byRule.Answer(t.Context(), bl); ok || err != nil {
			t.Errorf("%s: Answer = %v, %v", name, ok, err)
		}
	}
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		if n, err := b.byRule.Sweep(t.Context(), c); n != 0 || err != nil {
			t.Errorf("Sweep(%s) = %d, %v", c, n, err)
		}
	}
	for name, bl := range cases {
		if rec, ok := b.answered(t, bl); ok {
			t.Errorf("%s was answered: %+v", name, rec)
		}
	}
}

// What a rule keeps from the judgment agent: one with an answer the blockers
// it may answer, and one with a policy all of its kind and repository.
func TestWhatRulesKeepFromAModel(t *testing.T) {
	b := newBrokerWith(t, rules.Policies{"toy": &toy{}})
	raise := func(change func(*blocker.Input)) blocker.Blocker { t.Helper(); return b.raise(t, "acme", change) }
	other := "another"
	more := []string{"retry", "stop", "skip the test"}
	cases := map[string]struct {
		bl                 blocker.Blocker
		byAnswer, byPolicy bool
	}{
		"what it may answer":     {raise(nil), true, true},
		"level B":                {raise(func(in *blocker.Input) { in.Level = "B" }), false, true},
		"one more option":        {raise(func(in *blocker.Input) { in.Options = more }), false, true},
		"level B, other options": {raise(func(in *blocker.Input) { in.Level, in.Options = "B", more }), false, true},
		"another kind":           {raise(func(in *blocker.Input) { in.Kind = &other }), false, false},
		"another repository":     {raise(func(in *blocker.Input) { in.Repo = &other }), false, false},
		"no kind":                {raise(func(in *blocker.Input) { in.Kind = nil }), false, false},
		"another customer":       {b.raise(t, "globex", nil), false, false},
	}
	check := func(byPolicy bool) {
		t.Helper()
		for name, c := range cases {
			want := c.byAnswer
			if byPolicy {
				want = c.byPolicy
			}
			if got, err := b.byRule.Covers(t.Context(), c.bl); err != nil || got != want {
				t.Errorf("%s: Covers = %v, %v; want %v", name, got, err, want)
			}
		}
	}
	b.confirm(t, "acme", retry)
	check(false)
	b.confirm(t, "acme", withPolicy("none"))
	check(true)
}

// beforeAppend is a store on which something else happens just before the
// first append through it.
type beforeAppend struct {
	eventlog.Store
	once sync.Once
	do   func()
}

func (s *beforeAppend) Append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	s.once.Do(s.do)
	return s.Store.Append(ctx, after, events)
}

// A rule removed after it was matched, and before its answer is recorded,
// answers nothing.
func TestARemovedRuleAnswersNothing(t *testing.T) {
	b := newBroker(t)
	id := b.confirm(t, "acme", retry)
	bl := b.raise(t, "acme", nil)
	store := &beforeAppend{Store: b.store, do: func() {
		if err := b.rules.Remove(t.Context(), admin, "acme", id, 1); err != nil {
			t.Error(err)
		}
	}}
	racing := rules.NewAnswers(b.rules, answer.NewService(store, b.keys, b.signer,
		answer.ServiceOptions{Clock: func() time.Time { return now }}))
	if ok, err := racing.Answer(t.Context(), bl); ok || err != nil {
		t.Errorf("Answer = %v, %v", ok, err)
	}
	if _, ok := b.answered(t, bl); ok {
		t.Error("the removed rule answered")
	}
}

// Sweep answers what waited when the rule was confirmed, once, and looks
// again when the rules change.
func TestSweepAnswersWhatWaited(t *testing.T) {
	b := newBroker(t)
	first := b.raise(t, "acme", nil)
	person := b.raise(t, "acme", func(in *blocker.Input) { in.Level = "D" })
	sweep := func(want int) {
		t.Helper()
		if n, err := b.byRule.Sweep(t.Context(), "acme"); err != nil || n != want {
			t.Errorf("Sweep = %d, %v; want %d", n, err, want)
		}
	}
	sweep(0)
	b.confirm(t, "acme", retry)
	sweep(1)
	sweep(0)
	if rec, ok := b.answered(t, first); !ok || rec.Answer.By.Kind != answer.Rule {
		t.Errorf("the blocker that waited: %+v", rec)
	}
	if _, ok := b.answered(t, person); ok {
		t.Error("a level D blocker was answered")
	}
	second := b.raise(t, "acme", nil)
	site := b.raise(t, "acme", func(in *blocker.Input) { s := "acme/site"; in.Repo = &s })
	sweep(1)
	if _, ok := b.answered(t, second); !ok {
		t.Error("a blocker raised after the first sweep was missed")
	}
	other := retry
	other.Repo = "acme/site"
	b.confirm(t, "acme", other)
	sweep(1)
	if _, ok := b.answered(t, site); !ok {
		t.Error("a blocker raised before its rule was missed")
	}
}

// A blocker whose text was removed fails no sweep, and the others get their
// answers.
func TestSweepPassesOverRemovedBlockers(t *testing.T) {
	b := newBroker(t)
	gone, kept := b.raise(t, "acme", nil), b.raise(t, "acme", nil)
	if err := b.keys.RemoveRecord(t.Context(), "acme", gone.ID); err != nil {
		t.Fatal(err)
	}
	b.confirm(t, "acme", retry)
	if n, err := b.byRule.Sweep(t.Context(), "acme"); err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v; want 1", n, err)
	}
	if _, ok := b.answered(t, kept); !ok {
		t.Error("the blocker beside it got no answer")
	}
}

// overrule records ana's answer "stop" in place of bl's.
func (b *broker) overrule(t *testing.T, bl blocker.Blocker) {
	t.Helper()
	b.change(t, bl, "stop")
}

// change records ana's answer option in place of bl's.
func (b *broker) change(t *testing.T, bl blocker.Blocker, option string) {
	t.Helper()
	_, st, err := b.answers.Blocker(t.Context(), bl.Customer, bl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.answers.Reverse(t.Context(), answer.Given{
		Customer: bl.Customer, BlockerID: bl.ID, Option: option, Reason: "it fails each time",
		By:     answer.PersonAnswerer(operator, "https://id.example.com", "ana"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: now},
	}, st.AnswerSeq); err != nil {
		t.Fatal(err)
	}
}

// The second of a rule's answers that a person reverses drops the rule: it
// answers nothing more until a person confirms it again.
func TestTwoReversalsDropARule(t *testing.T) {
	b := newBroker(t)
	id := b.confirm(t, "acme", retry)
	byRule := func() (blocker.Blocker, bool) {
		t.Helper()
		bl := b.raise(t, "acme", nil)
		ok, err := b.byRule.Answer(t.Context(), bl)
		if err != nil {
			t.Fatal(err)
		}
		return bl, ok
	}
	stored := func() rules.Stored {
		t.Helper()
		all, err := b.rules.List(t.Context(), "acme")
		if err != nil || len(all) != 1 || all[0].ID != id {
			t.Fatalf("List = %+v, %v", all, err)
		}
		return all[0]
	}
	first, _ := byRule()
	second, _ := byRule()
	third, _ := byRule()
	b.overrule(t, first)
	if st := stored(); st.InForce == nil || st.InForce.Reversed != 1 {
		t.Fatalf("after one reversal: %+v", st)
	}
	b.overrule(t, second)
	if st := stored(); st.InForce != nil || st.Dropped == nil || st.Dropped.Reversed != rules.ReversalsToDrop {
		t.Fatalf("after two reversals: %+v", st)
	}
	if err := b.rules.Rollback(t.Context(), operator, "acme", id, 1); !errors.Is(err, rules.ErrNotBefore) {
		t.Errorf("a dropped version with none before it: %v, want ErrNotBefore", err)
	}
	open, ok := byRule()
	if ok {
		t.Error("a dropped rule answers")
	}
	b.overrule(t, third) // counts against nothing

	// The same rule can be proposed again, and only a person's yes to it
	// puts it back, counting from none.
	if n, err := b.rules.Propose(t.Context(), admin, "acme", []rules.Rule{retry}); err != nil || n != 1 {
		t.Fatalf("Propose = %d, %v", n, err)
	}
	st := stored()
	if st.Waiting == nil || st.Waiting.N != 2 || st.Dropped == nil {
		t.Fatalf("proposed again: %+v", st)
	}
	if ok, err := b.byRule.Answer(t.Context(), open); ok || err != nil {
		t.Errorf("a rule that waits answers: %v, %v", ok, err)
	}
	if err := b.rules.Confirm(t.Context(), operator, "acme", id, 2); err != nil {
		t.Fatal(err)
	}
	if st := stored(); st.InForce == nil || st.InForce.Reversed != 0 || st.Dropped != nil {
		t.Errorf("confirmed again: %+v", st)
	}
	if ok, err := b.byRule.Answer(t.Context(), open); !ok || err != nil {
		t.Errorf("the rule in force again: %v, %v", ok, err)
	}
}

// Reversing a person's answer counts against no rule, and a view restored
// from its snapshot counts on from where it was.
func TestReversalsCountOnlyAgainstTheRulesOwnAnswers(t *testing.T) {
	b := newBroker(t)
	b.confirm(t, "acme", retry)
	for range 3 {
		bl := b.raise(t, "acme", nil)
		if _, err := b.answers.Answer(t.Context(), answer.Given{
			Customer: "acme", BlockerID: bl.ID, Option: "retry",
			By:     answer.PersonAnswerer(operator, "https://id.example.com", "ana"),
			SignIn: answer.SignIn{Method: answer.OIDC, At: now},
		}); err != nil {
			t.Fatal(err)
		}
		b.overrule(t, bl)
	}
	all, err := b.rules.List(t.Context(), "acme")
	if err != nil || all[0].InForce == nil || all[0].InForce.Reversed != 0 {
		t.Fatalf("List = %+v, %v", all, err)
	}
	for i := range 2 {
		bl := b.raise(t, "acme", nil)
		if ok, err := b.byRule.Answer(t.Context(), bl); !ok || err != nil {
			t.Fatal(ok, err)
		}
		b.overrule(t, bl)
		events, err := b.store.Read(t.Context(), "acme", 1, 1000)
		if err != nil {
			t.Fatal(err)
		}
		// One view reads every event, the other starts from a snapshot
		// halfway.
		whole, half := rules.NewView(), rules.NewView()
		for n, e := range events {
			if n == len(events)-2 {
				snap, err := half.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				half = rules.NewView()
				if err := half.Restore(snap); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(whole.Apply(e), half.Apply(e)); err != nil {
				t.Fatal(err)
			}
		}
		x, _ := whole.Snapshot()
		y, _ := half.Snapshot()
		if !bytes.Equal(x, y) {
			t.Errorf("after %d reversals the restored view is %s, want %s", i+1, y, x)
		}
	}
}

// RuleOf names the rule that an answer is from, and nobody else.
func TestRuleOf(t *testing.T) {
	b := newBroker(t)
	id := b.confirm(t, "acme", retry)
	bl := b.raise(t, "acme", nil)
	if ok, err := b.byRule.Answer(t.Context(), bl); !ok || err != nil {
		t.Fatalf("Answer = %v, %v", ok, err)
	}
	rec, _ := b.answered(t, bl)
	if got := rules.RuleOf(rec.Answer.By); got != id {
		t.Errorf("RuleOf = %q, want %q", got, id)
	}
	if got := rules.RuleOf(ana); got != "" {
		t.Errorf("RuleOf a person = %q", got)
	}
}
