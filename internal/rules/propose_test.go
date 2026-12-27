package rules_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// reply records by's answer to bl.
func (b *broker) reply(t *testing.T, bl blocker.Blocker, by answer.Answerer, option, text string) {
	t.Helper()
	method := answer.OIDC
	if by.Kind == answer.Rule {
		method = answer.ConfirmedRule
	}
	if _, err := b.answers.Answer(t.Context(), answer.Given{
		Customer: bl.Customer, BlockerID: bl.ID, Option: option, Text: text, By: by,
		SignIn: answer.SignIn{Method: method, At: now},
	}); err != nil {
		t.Fatal(err)
	}
}

var ana = answer.PersonAnswerer(operator, "https://id.example.com", "ana")

// history raises a blocker of c for each of options and has ana answer it
// so, and returns their ids.
func (b *broker) history(t *testing.T, c eventlog.CustomerID, options ...string) []string {
	t.Helper()
	var ids []string
	for _, o := range options {
		bl := b.raise(t, c, nil)
		b.reply(t, bl, ana, o, "")
		ids = append(ids, bl.ID)
	}
	return ids
}

// sweep runs p for c and checks how many rules it proposed.
func sweep(t *testing.T, p *rules.Proposer, c eventlog.CustomerID, want int) {
	t.Helper()
	if n, err := p.Sweep(t.Context(), c); err != nil || n != want {
		t.Fatalf("Sweep = %d, %v; want %d", n, err, want)
	}
}

func (b *broker) list(t *testing.T, c eventlog.CustomerID) []rules.Stored {
	t.Helper()
	all, err := b.rules.List(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// The same answer three times in a row, by people, becomes a proposal that
// names the answers it comes from and answers nothing until a person
// confirms it.
func TestRepeatedAnswersBecomeAProposal(t *testing.T) {
	b := newBroker(t)
	p := rules.NewProposer(b.rules, b.answers)
	ids := b.history(t, "acme", "retry", "retry")
	sweep(t, p, "acme", 0)
	ids = append(ids, b.history(t, "acme", "retry")...)
	b.history(t, "globex", "retry", "retry") // another customer's do not count
	sweep(t, p, "acme", 1)
	sweep(t, p, "globex", 0)
	sweep(t, p, "acme", 0)

	all := b.list(t, "acme")
	want := retry
	want.Reason = ""
	if len(all) != 1 || all[0].InForce != nil || all[0].Waiting == nil || !all[0].Waiting.Rule.Equal(want) ||
		all[0].Waiting.ProposedBy != "" || !slices.Equal(all[0].Waiting.Answers, ids) {
		t.Fatalf("List = %+v, want %+v from %v", all, want, ids)
	}
	open := b.raise(t, "acme", nil)
	if ok, err := b.byRule.Answer(t.Context(), open); ok || err != nil {
		t.Fatalf("a proposal answers: %v, %v", ok, err)
	}
	// Another broker's proposer, reading the same log, proposes it no more.
	sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
	if err := b.rules.Confirm(t.Context(), operator, "acme", all[0].ID, 1); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.byRule.Answer(t.Context(), open); !ok || err != nil {
		t.Errorf("once confirmed: %v, %v", ok, err)
	}
	b.history(t, "acme", "stop", "stop", "stop")
	sweep(t, p, "acme", 0) // there is a rule for this kind already
}

// What is not the same answer by people, to the same choice, proposes
// nothing.
func TestWhatIsNotARepeatedAnswerProposesNothing(t *testing.T) {
	rule := answer.Answerer{Kind: answer.Rule, Name: "rule rul_x, version 1", Issuer: "dispatchyard", Subject: "rul_x/1", MaxLevel: blocker.LevelA}
	upToD := answer.PersonAnswerer(role.NewIdentity("lee@example.com", role.LevelD, role.Operator), "https://id.example.com", "lee")
	other := func(s string) *string { return &s }
	each := func(change func(int, *blocker.Input), by answer.Answerer, option, text string) func(*testing.T, *broker) {
		return func(t *testing.T, b *broker) {
			for i := range rules.AnswersToPropose + 1 {
				bl := b.raise(t, "acme", func(in *blocker.Input) {
					if change != nil {
						change(i, in)
					}
				})
				b.reply(t, bl, by, option, text)
			}
		}
	}
	for name, seed := range map[string]func(*testing.T, *broker){
		"answers that change": func(t *testing.T, b *broker) {
			b.history(t, "acme", "retry", "retry", "stop", "retry", "retry", "stop")
		},
		"answers nobody gave": each(nil, rule, "retry", ""),
		"level B":             each(func(_ int, in *blocker.Input) { in.Level = "B" }, upToD, "retry", ""),
		"answers with a text": each(nil, ana, "retry", "but only once"),
		"no kind":             each(func(_ int, in *blocker.Input) { in.Kind = nil }, ana, "retry", ""),
		"no repository":       each(func(_ int, in *blocker.Input) { in.Repo = nil }, ana, "retry", ""),
		"a repository each": each(func(i int, in *blocker.Input) {
			in.Repo = other("acme/" + string(rune('a'+i)))
		}, ana, "retry", ""),
		"other options each time": each(func(i int, in *blocker.Input) {
			in.Options = []string{"retry", string(rune('a' + i))}
		}, ana, "retry", ""),
		"the last overruled": func(t *testing.T, b *broker) {
			b.history(t, "acme", "retry", "retry")
			bl := b.raise(t, "acme", nil)
			b.reply(t, bl, ana, "retry", "")
			b.overrule(t, bl)
		},
		"a rule's own answers": func(t *testing.T, b *broker) {
			id := b.confirm(t, "acme", retry)
			for range rules.AnswersToPropose {
				if ok, err := b.byRule.Answer(t.Context(), b.raise(t, "acme", nil)); !ok || err != nil {
					t.Fatal(ok, err)
				}
			}
			if err := b.rules.Remove(t.Context(), admin, "acme", id, 1); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroker(t)
			seed(t, b)
			sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
			if all := b.list(t, "acme"); len(all) != 0 {
				t.Errorf("List = %+v", all)
			}
		})
	}
}

// After a person rejects a proposal, removes a rule or reverses it away, the
// broker proposes only from as many answers given since.
func TestADecisionAgainstARuleHoldsUntilNewAnswers(t *testing.T) {
	decide := map[string]func(*testing.T, *broker, string){
		"rejected": func(t *testing.T, b *broker, id string) {
			if err := b.rules.Reject(t.Context(), operator, "acme", id, 1); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(t *testing.T, b *broker, id string) {
			if err := b.rules.Confirm(t.Context(), operator, "acme", id, 1); err != nil {
				t.Fatal(err)
			}
			if err := b.rules.Remove(t.Context(), admin, "acme", id, 1); err != nil {
				t.Fatal(err)
			}
		},
		"dropped": func(t *testing.T, b *broker, id string) {
			if err := b.rules.Confirm(t.Context(), operator, "acme", id, 1); err != nil {
				t.Fatal(err)
			}
			for range rules.ReversalsToDrop {
				bl := b.raise(t, "acme", nil)
				if ok, err := b.byRule.Answer(t.Context(), bl); !ok || err != nil {
					t.Fatal(ok, err)
				}
				b.overrule(t, bl)
			}
		},
	}
	for name, against := range decide {
		t.Run(name, func(t *testing.T) {
			b := newBroker(t)
			p := rules.NewProposer(b.rules, b.answers)
			b.history(t, "acme", "retry", "retry", "retry")
			sweep(t, p, "acme", 1)
			id := b.list(t, "acme")[0].ID
			against(t, b, id)
			sweep(t, p, "acme", 0)
			sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
			b.history(t, "acme", "retry", "retry")
			sweep(t, p, "acme", 0)
			sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
			b.history(t, "acme", "retry")
			sweep(t, p, "acme", 1)
			all := b.list(t, "acme")
			if len(all) != 1 || all[0].ID != id || all[0].Waiting == nil || all[0].Waiting.N != 2 {
				t.Errorf("List = %+v, want version 2 of %s waiting", all, id)
			}
		})
	}
}

// A blocker whose text was removed counts for nothing, and the answers
// around it still make a proposal. A rule whose text was removed covers
// nothing, and another may take its place.
func TestRemovedTextProposesNothing(t *testing.T) {
	b := newBroker(t)
	p := rules.NewProposer(b.rules, b.answers)
	ids := b.history(t, "acme", "retry", "retry", "retry")
	if err := b.keys.RemoveRecord(t.Context(), "acme", ids[1]); err != nil {
		t.Fatal(err)
	}
	sweep(t, p, "acme", 0)
	b.history(t, "acme", "retry")
	sweep(t, p, "acme", 1)
	all := b.list(t, "acme")
	if len(all) != 1 {
		t.Fatalf("the rules: %+v", all)
	}
	if err := erase.NewService(b.store, b.keys, nil).Record(t.Context(), "ana", "acme", all[0].ID); err != nil {
		t.Fatal(err)
	}
	if all := b.list(t, "acme"); len(all) != 0 {
		t.Errorf("a removed rule is listed: %+v", all)
	}
	// Neither this proposer nor a new one proposes it again from the answers
	// given before, only from as many given since.
	for _, answers := range []int{0, 1, 1} {
		b.history(t, "acme", slices.Repeat([]string{"retry"}, answers)...)
		sweep(t, p, "acme", 0)
		sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
	}
	b.history(t, "acme", "retry")
	sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 1)
	if err := erase.NewService(b.store, b.keys, nil).Record(t.Context(), "ana", "acme", b.list(t, "acme")[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{retry}); err != nil {
		t.Errorf("another in its place: %v", err)
	}
	if all := b.list(t, "acme"); len(all) != 1 {
		t.Errorf("the rules after: %+v", all)
	}
}

// A proposer that runs on forgets the answers to a blocker whose text was
// removed, and all of them once the customer's were.
func TestAProposerForgetsRemovedBlockers(t *testing.T) {
	b := newBroker(t)
	erased := erase.NewService(b.store, b.keys, nil)
	p := rules.NewProposer(b.rules, b.answers)
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		ids := b.history(t, c, "retry", "retry")
		sweep(t, p, c, 0)
		if err := erased.Record(t.Context(), "ana", c, ids[0]); err != nil {
			t.Fatal(err)
		}
		b.history(t, c, "retry")
		sweep(t, p, c, 0)
		if n := p.Holds(c); n != 2 {
			t.Errorf("%s: it holds %d answers, want 2", c, n)
		}
	}
	b.history(t, "acme", "retry")
	sweep(t, p, "acme", 1)
	if err := erased.Customer(t.Context(), "ana", "globex"); err != nil {
		t.Fatal(err)
	}
	sweep(t, p, "globex", 0)
	if n := p.Holds("globex"); n != 0 {
		t.Errorf("it holds %d answers of a removed customer", n)
	}
}

// A blocker removed between being read and the proposal makes none.
func TestNoProposalFromABlockerJustRemoved(t *testing.T) {
	b := newBroker(t)
	ids := b.history(t, "acme", "retry", "retry", "retry")
	store := &beforeAppend{Store: b.store, do: func() {
		if err := erase.NewService(b.store, b.keys, nil).Record(t.Context(), "ana", "acme", ids[2]); err != nil {
			t.Fatal(err)
		}
	}}
	p := rules.NewProposer(rules.NewService(store, b.keys, rules.Options{Clock: func() time.Time { return now }}), b.answers)
	sweep(t, p, "acme", 0)
	if all := b.list(t, "acme"); len(all) != 0 {
		t.Errorf("proposed: %+v", all)
	}
}

// Only blockers of the last 90 days count.
func TestOldAnswersProposeNothing(t *testing.T) {
	for days, want := range map[int]int{89: 1, 91: 0} {
		b := newBroker(t)
		b.history(t, "acme", "retry", "retry", "retry")
		later := func() time.Time { return now.AddDate(0, 0, days) }
		p := rules.NewProposer(rules.NewService(b.store, b.keys, rules.Options{Clock: later}), b.answers)
		sweep(t, p, "acme", want)
	}
}

// A customer with as many rules as it may have gets no more proposed.
func TestAFullCustomerGetsNoProposal(t *testing.T) {
	b := newBroker(t)
	many := make([]rules.Rule, rules.MaxRules)
	for i := range many {
		many[i] = retry
		many[i].Repo = fmt.Sprintf("acme/repo-%d", i)
	}
	if _, err := b.rules.Propose(t.Context(), admin, "acme", many); err != nil {
		t.Fatal(err)
	}
	b.history(t, "acme", "retry", "retry", "retry")
	sweep(t, rules.NewProposer(b.rules, b.answers), "acme", 0)
}

// hookKeys calls hook before it opens the record that comes after skip others.
type hookKeys struct {
	blocker.Keys
	skip int
	hook func()
}

func (k *hookKeys) Decrypt(ctx context.Context, c eventlog.CustomerID, record string, sealed, binding []byte) ([]byte, error) {
	if k.skip--; k.skip == -1 {
		k.hook()
	}
	return k.Keys.Decrypt(ctx, c, record, sealed, binding)
}

// An answer overruled while the proposer reads it counts once, as what it
// says now, whenever that happens.
func TestAnAnswerOverruledMeanwhileCountsOnce(t *testing.T) {
	for skip := range 5 { // after the fifth, the proposer has the answer already
		b := newBroker(t)
		b.history(t, "acme", "retry", "retry")
		last := b.raise(t, "acme", nil)
		b.reply(t, last, ana, "retry", "")
		keys := &hookKeys{Keys: b.keys, skip: skip, hook: func() { b.overrule(t, last) }}
		answers := answer.NewService(b.store, keys, b.signer, answer.ServiceOptions{Clock: func() time.Time { return now }})
		p := rules.NewProposer(b.rules, answers)
		sweep(t, p, "acme", 0)
		if keys.skip >= 0 {
			t.Fatalf("only %d records were opened", skip-keys.skip)
		}
		sweep(t, p, "acme", 0)
		b.history(t, "acme", "stop")
		sweep(t, p, "acme", 0) // two blockers, not three
		b.history(t, "acme", "stop")
		sweep(t, p, "acme", 1)
		if got := b.list(t, "acme")[0].Waiting.Answers; len(got) != 3 || got[0] != last.ID {
			t.Errorf("proposed from %v", got)
		}
	}
}

// A blocker whose answer went away and came back is still one blocker.
func TestAnAnswerThatCameBackCountsOnce(t *testing.T) {
	b := newBroker(t)
	p := rules.NewProposer(b.rules, b.answers)
	first := b.raise(t, "acme", nil)
	b.reply(t, first, ana, "retry", "")
	b.history(t, "acme", "retry")
	sweep(t, p, "acme", 0)
	b.change(t, first, "stop")
	b.change(t, first, "retry")
	sweep(t, p, "acme", 0)
	b.history(t, "acme", "retry")
	sweep(t, p, "acme", 1)
}

// With more answers than one sweep reads, the proposer decides once it has
// read them all, so an old run that later answers contradict proposes
// nothing.
func TestALongHistoryIsReadInParts(t *testing.T) {
	b := newBroker(t)
	for i := range 197 {
		b.history(t, "acme", []string{"stop", "retry"}[i%2])
	}
	b.history(t, "acme", "retry", "retry", "retry", "stop")
	p := rules.NewProposer(b.rules, b.answers)
	sweep(t, p, "acme", 0)
	sweep(t, p, "acme", 0)
	b.history(t, "acme", "retry", "retry", "retry")
	sweep(t, p, "acme", 1)
}
