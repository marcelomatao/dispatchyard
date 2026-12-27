package rules

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

const (
	// AnswersToPropose is how many times in a row people give a kind of
	// blocker in a repository the same answer before the broker proposes a
	// rule that gives it.
	AnswersToPropose = 3
	// proposeWithin is how far back the blockers it looks at were raised.
	proposeWithin = 90 * 24 * time.Hour
	// readsPerSweep is how many answers one Sweep reads at most. A broker
	// that has just taken over has all of proposeWithin to read, and its
	// other work waits meanwhile.
	readsPerSweep = 200
)

// Proposer proposes rules from people's answers: AnswersToPropose answers in
// a row, by people, to level A blockers of one kind and repository that offer
// the same options, all choosing the same one and adding nothing to it. A
// rule it proposes answers nothing until a person confirms it, as any other.
// It proposes none for a kind and repository that has a rule in force or
// waiting, and after a person decides against one, or a rule's text is
// removed, only from answers given since. A blocker whose text was removed
// counts for nothing. It is safe for concurrent use.
type Proposer struct {
	rules    *Service
	blockers *answer.Service

	mu   sync.Mutex
	seen map[eventlog.CustomerID]*history
}

// scope is what one rule may be for.
type scope struct{ kind, repo string }

// history is what a Proposer knows of one customer's answers up to seq upTo.
type history struct {
	upTo uint64
	runs map[scope]run
	// due are the scopes with an answer that suggest has not looked at.
	due map[scope]bool
}

// run is the last people's answers to one kind of blocker that agree, oldest
// first, at most AnswersToPropose of them: what they say as a rule, and the
// blockers and the seqs of the answers.
type run struct {
	rule     Rule
	blockers []string
	seqs     []uint64
}

// NewProposer returns a Proposer that reads answers from blockers and
// proposes to rules, both on the same store.
func NewProposer(rules *Service, blockers *answer.Service) *Proposer {
	return &Proposer{rules: rules, blockers: blockers, seen: make(map[eventlog.CustomerID]*history)}
}

// Sweep reads customer c's answers since the last call, and returns how many
// rules it proposed from them. It reads an answer once, however often it is
// called, and one it failed to read again the next time. With more than
// readsPerSweep of them it goes on in the next call, and proposes only once
// it has read them all.
func (p *Proposer) Sweep(ctx context.Context, c eventlog.CustomerID) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.seen[c]
	if h == nil {
		h = &history{runs: make(map[scope]run), due: make(map[scope]bool)}
		p.seen[c] = h
	}
	if err := p.rules.forget(ctx, c, h); err != nil {
		return 0, err
	}
	all, err := p.blockers.Blockers(ctx, c)
	if err != nil {
		return 0, err
	}
	oldest := p.rules.clock().Add(-proposeWithin)
	all = slices.DeleteFunc(all, func(st blocker.Status) bool {
		return st.Level != blocker.LevelA || st.AnswerSeq <= h.upTo || st.RaisedAt.Before(oldest)
	})
	slices.SortFunc(all, func(a, b blocker.Status) int { return cmp.Compare(a.AnswerSeq, b.AnswerSeq) })
	more := len(all) > readsPerSweep
	for _, st := range all[:min(len(all), readsPerSweep)] {
		b, rec, seq, err := p.read(ctx, c, st.ID)
		if errors.Is(err, sealing.ErrRecordRemoved) {
			h.upTo = st.AnswerSeq // nobody can read this one again
			continue
		}
		if errors.Is(err, sealing.ErrKeyDestroyed) {
			return 0, nil // nobody can read this customer's blockers again
		}
		if err != nil {
			return 0, fmt.Errorf("rules: read the answer to %s: %w", st.ID, err)
		}
		if seq == st.AnswerSeq { // or it was overruled since, and is read anew next time
			h.add(b, rec.Answer, seq)
		}
		h.upTo = st.AnswerSeq
	}
	if more {
		return 0, nil
	}
	n := 0
	for s := range h.due {
		if r := h.runs[s]; len(r.blockers) == AnswersToPropose {
			ok, err := p.rules.suggest(ctx, c, r)
			if err != nil {
				return n, err
			}
			if ok {
				n++
			}
		}
		delete(h.due, s)
	}
	return n, nil
}

// read returns blocker id, the answer recorded to it, and that answer's seq.
func (p *Proposer) read(ctx context.Context, c eventlog.CustomerID, id string) (b blocker.Blocker, rec answer.Recorded, seq uint64, err error) {
	// The seq is read after the answer, so an answer replaced in between
	// comes with a seq that is not its own, and Sweep sees that.
	if rec, err = p.blockers.Recorded(ctx, c, id); err != nil {
		return b, rec, 0, err
	}
	b, st, err := p.blockers.Blocker(ctx, c, id)
	return b, rec, st.AnswerSeq, err
}

// add counts a, the answer recorded at seq to b, in the run of its scope, if
// a person gave it. One that does not agree with the run starts it over, and
// one that says more than an option ends it.
func (h *history) add(b blocker.Blocker, a answer.Answer, seq uint64) {
	s := scope{b.Kind, b.Repo}
	if a.By.Kind != answer.Person || s.kind == "" || s.repo == "" {
		return
	}
	next := Rule{Kind: b.Kind, Repo: b.Repo, Options: b.Options, Answer: a.Option}
	if a.Text != "" || next.Check() != nil {
		delete(h.runs, s)
		return
	}
	r := h.runs[s]
	if !r.rule.Equal(next) {
		r = run{rule: next}
	}
	if i := slices.Index(r.blockers, b.ID); i >= 0 { // it was answered so before, and overruled twice since
		r.blockers = slices.Delete(slices.Clone(r.blockers), i, i+1)
		r.seqs = slices.Delete(slices.Clone(r.seqs), i, i+1)
	}
	r.blockers, r.seqs = append(r.blockers, b.ID), append(r.seqs, seq)
	if extra := len(r.seqs) - AnswersToPropose; extra > 0 {
		r.blockers, r.seqs = slices.Clone(r.blockers[extra:]), slices.Clone(r.seqs[extra:])
	}
	h.runs[s], h.due[s] = r, true
}

// forget takes out of h what it holds of customer c's blockers whose text
// was removed.
func (s *Service) forget(ctx context.Context, c eventlog.CustomerID, h *history) error {
	return wrap("read", s.logs.Read(ctx, c, func(v *View) error {
		for at, r := range h.runs {
			kept := run{rule: r.rule}
			for i, id := range r.blockers {
				if !v.destroyed && !v.removed[id] {
					kept.blockers, kept.seqs = append(kept.blockers, id), append(kept.seqs, r.seqs[i])
				}
			}
			switch len(kept.blockers) {
			case 0:
				delete(h.runs, at)
			case len(r.blockers):
			default:
				h.runs[at] = kept
			}
		}
		return nil
	}))
}

// suggest records the broker's proposal of r's rule, and reports whether it
// did: not when a rule for its scope is in force or waits, when any of r's
// answers is from before a person decided against one or the text of any rule
// was removed, which may be this one's, when the text of any of r's blockers
// was, or when the customer has MaxRules.
func (s *Service) suggest(ctx context.Context, c eventlog.CustomerID, r run) (bool, error) {
	proposed := false
	err := s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		proposed = false
		if v.destroyed || r.seqs[0] <= v.textRemoved || slices.ContainsFunc(r.blockers, func(id string) bool { return v.removed[id] }) {
			return nil, nil
		}
		have, err := s.open(ctx, c, v, true)
		if err != nil {
			return nil, err
		}
		id, next, _ := place(have, v, r.rule)
		if i := slices.IndexFunc(have, func(h Stored) bool { return h.ID == id }); i >= 0 {
			if h := have[i]; h.InForce != nil || h.Waiting != nil || r.seqs[0] <= h.since {
				return nil, nil
			}
		}
		if count(have) >= MaxRules {
			return nil, nil
		}
		e, err := s.proposal(ctx, c, id, next, r.rule, "", r.blockers, s.now())
		if err != nil {
			return nil, err
		}
		proposed = true
		return []eventlog.Event{e}, nil
	})
	return proposed && err == nil, wrap("propose", err)
}
