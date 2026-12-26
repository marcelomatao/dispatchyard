package rules

import (
	"context"
	"errors"
	"fmt"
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

// swept is how far Sweep has looked for one customer: at every blocker up to
// seq blocker, with the rules as of seq rule.
type swept struct{ blocker, rule uint64 }

// NewAnswers returns an Answers that matches with rules and records with
// blockers, both on the same store.
func NewAnswers(rules *Service, blockers *answer.Service) *Answers {
	return &Answers{rules: rules, blockers: blockers, seen: make(map[eventlog.CustomerID]swept)}
}

// Answer answers b from the rule in force that covers it, and reports
// whether it did. It leaves alone, with no error, a blocker of another level
// or that no rule covers, and one that got its answer or passed its deadline
// meanwhile.
func (a *Answers) Answer(ctx context.Context, b blocker.Blocker) (bool, error) {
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
		return a.record(ctx, b, st.ID, *st.InForce)
	}
	return false, nil
}

// record answers b with version v of rule id, if v is still in force when
// the answer is recorded.
func (a *Answers) record(ctx context.Context, b blocker.Blocker, id string, v Version) (bool, error) {
	_, err := a.blockers.Answer(ctx, answer.Given{
		Customer: b.Customer, BlockerID: b.ID, Option: v.Rule.Answer, Reason: v.Rule.Reason,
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

// ofAnswerer returns the rule and version that answerer made was from, or
// false for anyone else's.
func ofAnswerer(was answer.Reversed) (id string, n int, ok bool) {
	id, version, found := strings.Cut(was.Subject, "/")
	n, err := strconv.Atoi(version)
	return id, n, was.Kind == answer.Rule.String() && found && err == nil
}

// Sweep answers customer c's open blockers of level A that a rule in force
// covers: those raised before the rule was confirmed, and any that Answer
// missed because a broker stopped. It opens each blocker once for each
// change of the rules, and one that failed again the next time. One that
// fails does not keep the others waiting.
func (a *Answers) Sweep(ctx context.Context, c eventlog.CustomerID) (int, error) {
	changed, some, err := a.rules.inForce(ctx, c)
	if err != nil || !some {
		return 0, err
	}
	a.mu.Lock()
	last := a.seen[c]
	a.mu.Unlock()
	if last.rule != changed {
		last = swept{rule: changed}
	}
	all, err := a.blockers.Blockers(ctx, c)
	if err != nil {
		return 0, err
	}
	n, from := 0, last.blocker
	var failed []error
	for _, st := range all {
		if st.Seq <= from {
			continue
		}
		if st.Level == blocker.LevelA && st.AnswerSeq == 0 {
			ok, err := a.open(ctx, c, st.ID)
			if err != nil {
				failed = append(failed, err)
			}
			if ok {
				n++
			}
		}
		if len(failed) == 0 {
			last.blocker = st.Seq
		}
	}
	a.mu.Lock()
	a.seen[c] = last
	a.mu.Unlock()
	return n, errors.Join(failed...)
}

// open answers customer c's blocker id if a rule covers it. One whose
// customer's key was destroyed can be read by nobody, and is left.
func (a *Answers) open(ctx context.Context, c eventlog.CustomerID, id string) (bool, error) {
	b, _, err := a.blockers.Blocker(ctx, c, id)
	if errors.Is(err, sealing.ErrKeyDestroyed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return a.Answer(ctx, b)
}
