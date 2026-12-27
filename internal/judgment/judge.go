package judgment

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/mask"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

const (
	// MaxLevel is the highest level the judgment agent is given. The limit
	// that holds, whatever this says, is answer.KindMayAnswer's.
	MaxLevel = blocker.LevelB
	// DefaultCallsAnHour is the most model calls made for a customer in an
	// hour when Options name no other number.
	DefaultCallsAnHour = 60
	// maxQuestions is the most blockers in one digest.
	maxQuestions = 10
	// A digest that failed is tried again after firstWait, and then after
	// twice as long each time, up to lastWait.
	firstWait = time.Minute
	lastWait  = 30 * time.Minute
)

// Model is a model to call, and the account to call it with, as the
// model-account plugin names both.
type Model struct{ Account, Name string }

// Options configure NewJudge.
type Options struct {
	// Small judges every digest, and Top, when it is set, what Small was
	// not sure of.
	Small, Top Model
	// CallsAnHour is the most model calls made for a customer in an hour;
	// zero means DefaultCallsAnHour. Blockers over it wait for a person.
	CallsAnHour int
	// Agent runs the judgment agent; required.
	Agent Runner
	// Left, when set, is called once with each blocker that judgment leaves
	// to people, now or for a while: the notifier, for one.
	Left func(context.Context, blocker.Blocker)
	// Clock gives the time. Nil means time.Now.
	Clock func() time.Time
	// Logger gets what goes wrong with one digest. Nil discards it.
	Logger *slog.Logger
}

// Judge judges the open blockers of customers. Only the broker that leads
// runs one. It is safe for concurrent use, by one caller for each customer.
type Judge struct {
	logs     *views.Logs[*View]
	blockers *answer.Service
	rules    *rules.Service
	byRule   *rules.Answers
	notes    *NotesService
	models   modelaccountv1.ModelAccountClient
	opts     Options

	mu    sync.Mutex
	left  map[eventlog.CustomerID]map[string]bool
	waits map[raiser]wait
}

// raiser is one agent of one customer.
type raiser struct {
	customer eventlog.CustomerID
	agent    string
}

// wait is until when the blockers of one agent are left alone after a digest
// of them failed, and for how long that is.
type wait struct {
	until time.Time
	last  time.Duration
}

// NewJudge returns a Judge of the blockers in store that calls models
// through models. rs and blockers are on the same store.
func NewJudge(store eventlog.Store, keys blocker.Keys, rs *rules.Service, blockers *answer.Service,
	models modelaccountv1.ModelAccountClient, opts Options) *Judge {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.CallsAnHour == 0 {
		opts.CallsAnHour = DefaultCallsAnHour
	}
	if opts.Left == nil {
		opts.Left = func(context.Context, blocker.Blocker) {}
	}
	return &Judge{logs: views.NewLogs(store, NewView), blockers: blockers, rules: rs, byRule: rules.NewAnswers(rs, blockers),
		notes: NewNotesService(store, keys, opts.Clock), models: models, opts: opts,
		left: make(map[eventlog.CustomerID]map[string]bool), waits: make(map[raiser]wait)}
}

// Judges reports whether a Judge judges blockers like b: of a level it may
// answer, with options to choose from. Any other is for people at once.
func Judges(b blocker.Blocker) bool { return b.Level <= MaxLevel && len(b.Options) > 0 }

// Sweep judges customer c's open blockers that were not judged yet, one
// digest for each agent that raised any, and returns how many it answered. A
// digest that fails does not keep the others waiting.
func (j *Judge) Sweep(ctx context.Context, c eventlog.CustomerID) (int, error) {
	open, err := j.open(ctx, c)
	if errors.Is(err, sealing.ErrKeyDestroyed) {
		return 0, nil // nobody can read this customer's blockers again
	}
	if err != nil {
		return 0, err
	}
	slices.SortStableFunc(open, func(a, b blocker.Blocker) int { return cmp.Compare(a.Agent, b.Agent) })
	n := 0
	for len(open) > 0 {
		k := 1
		for k < min(len(open), maxQuestions) && open[k].Agent == open[0].Agent {
			k++
		}
		answered, err := j.digest(ctx, c, open[:k])
		if err != nil {
			return n, err
		}
		n, open = n+answered, open[k:]
	}
	return n, nil
}

// open returns customer c's blockers to judge, in the order they were
// raised, and forgets those left to people that are open no more.
func (j *Judge) open(ctx context.Context, c eventlog.CustomerID) ([]blocker.Blocker, error) {
	all, err := j.blockers.Blockers(ctx, c)
	if err != nil {
		return nil, err
	}
	now := j.opts.Clock()
	all = slices.DeleteFunc(all, func(st blocker.Status) bool {
		return st.Level > MaxLevel || st.AnswerSeq != 0 || !st.Deadline.IsZero() && !now.Before(st.Deadline)
	})
	err = j.logs.Read(ctx, c, func(v *View) error {
		all = slices.DeleteFunc(all, func(st blocker.Status) bool { return v.judged[st.ID] })
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("judgment: read what was judged: %w", err)
	}
	var out, theirs []blocker.Blocker
	still := make(map[string]bool)
	for _, st := range all {
		b, _, err := j.blockers.Blocker(ctx, c, st.ID)
		if err != nil {
			return nil, err
		}
		if !Judges(b) {
			continue
		}
		// A rule comes first, also one confirmed a moment ago. Its policy is
		// for the rules' own sweep to ask.
		byRule, err := j.byRule.AnswerWithoutPolicy(ctx, b)
		if err != nil {
			j.opts.Logger.WarnContext(ctx, "judgment: answer by a rule", "customer", string(c), "blocker", b.ID, "err", err)
		}
		if byRule {
			continue
		}
		// Where the team has a rule for the blocker, or a policy for its kind
		// and repository, no model chooses in its place.
		ruled, err := j.byRule.Covers(ctx, b)
		if err != nil {
			return nil, err
		}
		still[b.ID] = true
		if ruled {
			theirs = append(theirs, b)
		} else {
			out = append(out, b)
		}
	}
	defer func() { j.leave(ctx, c, theirs) }() // once j.mu is free
	j.mu.Lock()
	defer j.mu.Unlock()
	kept := make(map[string]bool)
	for id := range j.left[c] {
		if still[id] {
			kept[id] = true
		}
	}
	j.left[c] = kept
	return out, nil
}

// digest judges bs, all raised by one agent of customer c, and returns how
// many it answered. An error is the log's; anything that goes wrong with the
// digest itself leaves bs to people and is tried again later.
func (j *Judge) digest(ctx context.Context, c eventlog.CustomerID, bs []blocker.Blocker) (int, error) {
	from, now := raiser{c, bs[0].Agent}, j.opts.Clock()
	j.mu.Lock()
	w := j.waits[from]
	j.mu.Unlock()
	if now.Before(w.until) {
		j.leave(ctx, c, bs)
		return 0, nil
	}
	calls := 0
	if err := j.logs.Read(ctx, c, func(v *View) error { calls = v.callsSince(now.Add(-callsKept)); return nil }); err != nil {
		return 0, fmt.Errorf("judgment: read the calls: %w", err)
	}
	if calls+agent.MaxAsks > j.opts.CallsAnHour {
		j.leave(ctx, c, bs)
		return 0, nil
	}
	d, err := j.newDigest(ctx, c, bs)
	if err != nil {
		return 0, err
	}
	s := session{judge: j, customer: c}
	proposals, failed := s.run(ctx, d)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	j.mu.Lock()
	if failed == nil {
		delete(j.waits, from)
	} else {
		last := min(max(2*w.last, firstWait), lastWait)
		j.waits[from] = wait{until: now.Add(last), last: last}
	}
	j.mu.Unlock()
	var ids []string
	if failed != nil {
		j.opts.Logger.WarnContext(ctx, "judgment: a digest failed", "customer", string(c), "agent", from.agent, "err", failed)
	} else {
		for _, b := range bs {
			ids = append(ids, b.ID)
		}
	}
	// It is recorded before any answer: a broker that stops in between
	// leaves the blockers to people, and pays for no digest twice.
	if err := j.record(ctx, c, judgedData{Blockers: ids, Calls: s.calls}); err != nil {
		return 0, err
	}
	n := 0
	for i, b := range bs {
		k := slices.IndexFunc(proposals, func(p agent.Proposal) bool { return p.N == i+1 })
		if k >= 0 {
			ok, err := j.answer(ctx, b, proposals[k])
			if err != nil {
				j.opts.Logger.WarnContext(ctx, "judgment: record an answer", "customer", string(c), "blocker", b.ID, "err", err)
			}
			if ok {
				n++
			}
			if err == nil {
				continue
			}
		}
		j.leave(ctx, c, bs[i:i+1])
	}
	return n, nil
}

// newDigest is bs as the agent gets them, with c's notes and rules.
func (j *Judge) newDigest(ctx context.Context, c eventlog.CustomerID, bs []blocker.Blocker) (agent.Digest, error) {
	notes, err := j.notes.Read(ctx, c)
	if err != nil {
		return agent.Digest{}, err
	}
	have, err := j.rules.List(ctx, c)
	if err != nil {
		return agent.Digest{}, err
	}
	d := agent.Digest{Notes: notes.Text, Top: j.opts.Top != Model{}}
	for _, st := range have {
		if st.InForce != nil && st.InForce.Rule.Policy == nil {
			r := st.InForce.Rule
			d.Rules = append(d.Rules, agent.Rule{Kind: r.Kind, Repo: r.Repo, Answer: r.Answer, Reason: r.Reason})
		}
	}
	for i, b := range bs {
		q := agent.Question{N: i + 1, Kind: b.Kind, Repo: b.Repo, Question: b.Question, HoldsUp: b.HoldsUp, Options: b.Options}
		for _, ev := range b.Evidence {
			q.Evidence = append(q.Evidence, agent.Evidence{Text: ev.Text, Source: ev.Source, SeenAt: ev.SeenAt.UTC().Format(time.RFC3339)})
		}
		d.Questions = append(d.Questions, q)
	}
	return d, nil
}

func (j *Judge) record(ctx context.Context, c eventlog.CustomerID, d judgedData) error {
	if len(d.Blockers) == 0 && len(d.Calls) == 0 {
		return nil
	}
	e, err := newEvent(c, JudgedType, brokerActor, d, j.opts.Clock())
	if err != nil {
		return err
	}
	err = j.logs.Append(ctx, c, func(*View) ([]eventlog.Event, error) { return []eventlog.Event{e}, nil })
	if err != nil {
		return fmt.Errorf("judgment: record a digest: %w", err)
	}
	return nil
}

// answer records what p proposes as the judgment agent's answer to b, and
// reports whether it did: not when b got its answer or passed its deadline
// meanwhile.
func (j *Judge) answer(ctx context.Context, b blocker.Blocker, p agent.Proposal) (bool, error) {
	_, err := j.blockers.Answer(ctx, answer.Given{
		Customer: b.Customer, BlockerID: b.ID, Option: b.Options[p.Option-1], Reason: mask.Mask(p.Reason),
		SignIn: answer.SignIn{Method: answer.CheckedProposal, At: j.opts.Clock()},
		By: answer.Answerer{Kind: answer.Judgment, Name: "judgment agent", Issuer: answer.BrokerIssuer,
			Subject: "judgment", MaxLevel: MaxLevel},
	})
	if errors.Is(err, answer.ErrAnswered) || errors.Is(err, answer.ErrPastDeadline) {
		return false, nil
	}
	return err == nil, err
}

// leave tells Left of each of bs that it was not told of yet.
func (j *Judge) leave(ctx context.Context, c eventlog.CustomerID, bs []blocker.Blocker) {
	for _, b := range bs {
		j.mu.Lock()
		told := j.left[c][b.ID]
		if !told {
			j.left[c][b.ID] = true
		}
		j.mu.Unlock()
		if !told {
			j.opts.Left(ctx, b)
		}
	}
}
