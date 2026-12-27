package rules

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// errOutOfForce is the decision's own refusal when the rule changed or
// ended between being matched and answering.
var errOutOfForce = errors.New("rules: the rule is no longer in force as it was matched")

// Answers records the answers rules give: a blocker of level A that a rule
// in force covers is answered with the rule's option, signed as the rule's.
// It is safe for concurrent use.
type Answers struct {
	rules    *Service
	blockers *answer.Service

	mu   sync.Mutex
	seen map[eventlog.CustomerID]swept
}

// swept is what Sweep did about one customer's open blockers, by id, with the
// rules as of seq rule.
type swept struct {
	rule uint64
	// done are those that need no other look until the rules change, and
	// failed how often another one failed.
	done   map[string]bool
	failed map[string]int
}

// NewAnswers returns an Answers that matches with rules and records with
// blockers, both on the same store.
func NewAnswers(rules *Service, blockers *answer.Service) *Answers {
	return &Answers{rules: rules, blockers: blockers, seen: make(map[eventlog.CustomerID]swept)}
}

// Answer answers b from the rule in force that covers it, and reports
// whether it did. It leaves alone, with no error, a blocker of another level
// or that no rule covers, one that a rule's policy chooses nothing for, and
// one that got its answer or passed its deadline meanwhile. A policy that
// fails on b answers nothing either, with an error to log, and one whose
// plugin does not answer holds up the caller for policyWait at most.
func (a *Answers) Answer(ctx context.Context, b blocker.Blocker) (bool, error) {
	return a.answer(ctx, b, newTurn())
}

// AnswerWithoutPolicy is Answer for the rules that hold an answer: one that
// holds a policy is not asked, and answers nothing.
func (a *Answers) AnswerWithoutPolicy(ctx context.Context, b blocker.Blocker) (bool, error) {
	return a.answer(ctx, b, nil)
}

// answer is Answer, asking policies within t, or none when t is nil.
func (a *Answers) answer(ctx context.Context, b blocker.Blocker, t *turn) (bool, error) {
	if b.Level != blocker.LevelA || b.Kind == "" || b.Repo == "" {
		return false, nil
	}
	have, err := a.rules.List(ctx, b.Customer)
	if err != nil {
		return false, err
	}
	for _, st := range have {
		if st.InForce == nil || !st.InForce.Rule.Covers(b) {
			continue
		}
		return a.record(ctx, b, st.ID, *st.InForce, t)
	}
	return false, nil
}

// Covers reports whether a rule in force keeps b from the judgment agent,
// whatever it chooses: one with an answer keeps what it may answer, and one
// with a policy every blocker of its kind and repository, whatever b's level
// and options. When no rule answered such a b, only people should.
func (a *Answers) Covers(ctx context.Context, b blocker.Blocker) (bool, error) {
	have, err := a.rules.List(ctx, b.Customer)
	return slices.ContainsFunc(have, func(st Stored) bool {
		if st.InForce == nil {
			return false
		}
		r := st.InForce.Rule
		return r.Policy != nil && r.sameScope(Rule{Kind: b.Kind, Repo: b.Repo}) || b.Level == blocker.LevelA && r.Covers(b)
	}), err
}

// record answers b with version v of rule id, if v is still in force when
// the answer is recorded. It asks v's policy, if any, within t, and answers
// nothing by one when t is nil.
func (a *Answers) record(ctx context.Context, b blocker.Blocker, id string, v Version, t *turn) (bool, error) {
	option := v.Rule.Answer
	if v.Rule.Policy != nil {
		if t == nil {
			return false, nil
		}
		var err error
		if option, err = t.decide(ctx, a.rules.policies, *v.Rule.Policy, b); option == "" {
			return false, err
		}
	}
	_, err := a.blockers.Answer(ctx, answer.Given{
		Customer: b.Customer, BlockerID: b.ID, Option: option, Reason: v.Rule.Reason,
		SignIn: answer.SignIn{Method: answer.ConfirmedRule, At: v.ConfirmedAt},
		// The answer is appended only if nothing was recorded since this
		// looked, so a rule that a person has just removed answers nothing.
		Authorize: func(ctx context.Context, b blocker.Blocker) (answer.Answerer, error) {
			now, err := a.rules.List(ctx, b.Customer)
			if err != nil {
				return answer.Answerer{}, err
			}
			for _, st := range now {
				if st.ID == id && st.InForce != nil && st.InForce.N == v.N && st.InForce.Rule.Covers(b) {
					return answerer(id, v.N), nil
				}
			}
			return answer.Answerer{}, errOutOfForce
		},
	})
	switch {
	case errors.Is(err, answer.ErrAnswered), errors.Is(err, answer.ErrPastDeadline), errors.Is(err, errOutOfForce):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("rules: answer %s: %w", b.ID, err)
	}
	return true, nil
}

// answerer is version n of rule id as who answered.
func answerer(id string, n int) answer.Answerer {
	return answer.Answerer{Kind: answer.Rule, Name: fmt.Sprintf("rule %s, version %d", id, n),
		Issuer: answer.BrokerIssuer, Subject: fmt.Sprintf("%s/%d", id, n), MaxLevel: blocker.LevelA}
}

// RuleOf returns the id of the rule that by is, or "" for anyone else.
func RuleOf(by answer.Answerer) string {
	id, _, _ := ofAnswerer(answer.Reversed{Kind: by.Kind.String(), Subject: by.Subject})
	return id
}

// ofAnswerer returns the rule and version that answerer made was from, or
// false for anyone else's.
func ofAnswerer(was answer.Reversed) (id string, n int, ok bool) {
	id, version, found := strings.Cut(was.Subject, "/")
	n, err := strconv.Atoi(version)
	if was.Kind != answer.Rule.String() || !found || err != nil {
		return "", 0, false
	}
	return id, n, true
}

// Sweep answers the open blockers of level A of customers cs that a rule in
// force covers: those raised before the rule was confirmed, and any that
// Answer missed because a broker stopped. It opens each blocker once for each
// change of the rules, and one that failed again the next time. One that
// fails does not keep the others waiting: a policy plugin that does not
// answer is asked nothing more in this sweep, all plugins together get
// sweepWait, and the customers and the blockers with the fewest failures go
// first.
func (a *Answers) Sweep(ctx context.Context, cs ...eventlog.CustomerID) (int, error) {
	type item struct {
		c  eventlog.CustomerID
		id string
		// ofAll is how often any of c's open blockers failed, and failed how
		// often this one did.
		ofAll, failed int
	}
	var todo []item
	var errs []error
	seen := make(map[eventlog.CustomerID]swept)
	for _, c := range cs {
		s, ids, err := a.toOpen(ctx, c)
		if err != nil {
			errs = append(errs, fmt.Errorf("customer %s: %w", c, err))
			continue
		}
		seen[c] = s
		ofAll := 0
		for _, k := range s.failed {
			ofAll += k
		}
		for _, id := range ids {
			todo = append(todo, item{c, id, ofAll, s.failed[id]})
		}
	}
	slices.SortStableFunc(todo, func(x, y item) int {
		return cmp.Or(cmp.Compare(x.ofAll, y.ofAll), cmp.Compare(x.failed, y.failed))
	})
	n, t := 0, newTurn()
	for _, it := range todo {
		ok, err := a.open(ctx, it.c, it.id, t)
		switch {
		case errors.Is(err, errLater):
		case err != nil:
			seen[it.c].failed[it.id]++
			errs = append(errs, fmt.Errorf("customer %s, blocker %s: %w", it.c, it.id, err))
		default:
			seen[it.c].done[it.id] = true
		}
		if ok {
			n++
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	maps.Copy(a.seen, seen)
	return n, errors.Join(errs...)
}

// toOpen returns the ids of customer c's blockers that Sweep is to look at,
// in the order they were raised, and what it did about c's before, without
// those that are open no more.
func (a *Answers) toOpen(ctx context.Context, c eventlog.CustomerID) (swept, []string, error) {
	now := swept{done: make(map[string]bool), failed: make(map[string]int)}
	changed, some, err := a.rules.inForce(ctx, c)
	if err != nil || !some {
		return now, nil, err
	}
	now.rule = changed
	a.mu.Lock()
	last := a.seen[c]
	a.mu.Unlock()
	if last.rule != changed {
		last = swept{}
	}
	all, err := a.blockers.Blockers(ctx, c)
	if err != nil {
		return now, nil, err
	}
	var ids []string
	at := a.rules.clock()
	for _, st := range all {
		switch {
		case st.Level != blocker.LevelA, st.AnswerSeq != 0, !st.Deadline.IsZero() && !at.Before(st.Deadline):
		case last.done[st.ID]:
			now.done[st.ID] = true
		default:
			now.failed[st.ID] = last.failed[st.ID]
			ids = append(ids, st.ID)
		}
	}
	return now, ids, nil
}

// open answers customer c's blocker id if a rule covers it, asking policies
// within t. One whose customer's key was destroyed can be read by nobody, and
// is left.
func (a *Answers) open(ctx context.Context, c eventlog.CustomerID, id string, t *turn) (bool, error) {
	b, _, err := a.blockers.Blocker(ctx, c, id)
	if errors.Is(err, sealing.ErrKeyDestroyed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ok, err := a.answer(ctx, b, t)
	if errors.Is(err, errPolicy) {
		return false, nil // it would fail again
	}
	return ok, err
}
