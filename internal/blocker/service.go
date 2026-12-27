package blocker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

var (
	// ErrNoSession is returned for a session that does not exist or is not
	// the caller's agent's own; the two are not told apart.
	ErrNoSession = errors.New("blocker: no such session of this agent")
	// ErrStaleSession is returned for a session of the caller's agent whose
	// heartbeats stopped: its deadline passed, whether or not it is marked
	// stale yet. A heartbeat brings it back.
	ErrStaleSession = errors.New("blocker: the session is stale")
)

// Keys seal and open blockers' sensitive fields; *sealing.Keyring is one.
type Keys interface {
	Sealer
	Opener
}

// Options configure NewService.
type Options struct {
	// Clock gives the time a blocker is raised at. Nil means time.Now.
	Clock func() time.Time
	// Checks are the checks before a blocker is recorded; zero fields take
	// their defaults.
	Checks Checks
	// Raised, when set, is called with each new blocker once it is
	// recorded, masked as the log keeps it, and never with a repeat. It
	// must return soon: the agent's call waits for it.
	Raised func(context.Context, Blocker)
}

// Raised is what Service.Raise did.
type Raised struct {
	// ID is the recorded blocker's id.
	ID string
	// Duplicate is set when the blocker repeated an open one of the same
	// agent: ID is then that one's, and nothing new was recorded.
	Duplicate bool
}

// Service records the blockers agents raise, each in its caller's
// customer's log, once the blocker passes its checks. It decides from the
// log's head and appends after it (views.Runner.Append), so brokers sharing
// a log agree. It is safe for concurrent use.
type Service struct {
	store  eventlog.Store
	keys   Opener
	intake *Intake
	checks Checks
	raised func(context.Context, Blocker)

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerLog
}

// customerLog is one customer's view of the log, kept between calls.
type customerLog struct {
	mu sync.Mutex // held while the runner is used
	r  *views.Runner[*View]
}

// NewService returns a Service on store that seals with keys.
func NewService(store eventlog.Store, keys Keys, opts Options) *Service {
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Service{
		store: store, keys: keys, intake: NewIntake(keys, clock), checks: opts.Checks.withDefaults(), raised: opts.Raised,
		byCustomer: make(map[eventlog.CustomerID]*customerLog),
	}
}

// Raise checks input (ErrInvalid), masks and seals it, and records the
// blocker in the caller's customer's log once it passes the checks before
// anyone sees it, in this order: its evidence is fresh (ErrStaleEvidence,
// which asks the agent to recheck its last step), its session is a live one
// of the caller's agent (ErrNoSession, ErrStaleSession), and it does not
// repeat an open blocker of the same agent. A repeat records nothing and
// returns the open blocker's id, marked Duplicate; so does every refusal
// record nothing.
func (s *Service) Raise(ctx context.Context, caller Caller, input Input) (Raised, error) {
	b, e, err := s.intake.Raise(ctx, caller, input)
	if err != nil {
		return Raised{}, err
	}
	now := b.RaisedAt
	if err := s.checks.fresh(b, now); err != nil {
		return Raised{}, err
	}
	var out Raised
	err = s.append(ctx, caller.Customer, func(v *View) ([]eventlog.Event, error) {
		out = Raised{ID: b.ID}
		if err := liveSession(v, caller.Agent, b.SessionID, now); err != nil {
			return nil, err
		}
		for _, r := range v.candidates(caller.Agent, now, s.checks) {
			earlier, err := s.read(ctx, caller.Customer, r.Seq)
			if errors.Is(err, sealing.ErrRecordRemoved) {
				continue // nobody can tell what it asked
			}
			if err != nil {
				return nil, err
			}
			if s.checks.duplicate(b, earlier, now) {
				out = Raised{ID: earlier.ID, Duplicate: true}
				return nil, nil
			}
		}
		return []eventlog.Event{e}, nil
	})
	if err != nil {
		return Raised{}, err
	}
	if !out.Duplicate && s.raised != nil {
		s.raised(ctx, b)
	}
	return out, nil
}

// read opens the blocker raised by customer c's event at seq.
func (s *Service) read(ctx context.Context, c eventlog.CustomerID, seq uint64) (Blocker, error) {
	events, err := s.store.Read(ctx, c, seq, 1)
	if err != nil {
		return Blocker{}, brokerError{fmt.Errorf("blocker: read event %d: %w", seq, err)}
	}
	if len(events) != 1 || events[0].Seq != seq {
		return Blocker{}, brokerError{fmt.Errorf("blocker: event %d is not in the log", seq)}
	}
	b, err := Open(ctx, s.keys, c, events[0])
	if err != nil {
		return Blocker{}, brokerError{err}
	}
	return b, nil
}

// liveSession returns nil when session id is agent's and its heartbeat
// deadline has not passed at now.
func liveSession(v *View, agent, id string, now time.Time) error {
	sess, ok := v.Session(id)
	if !ok || sess.Agent != agent {
		return ErrNoSession
	}
	if sess.Stale || !now.Before(sess.StaleAt) {
		return ErrStaleSession
	}
	return nil
}

// refusal is decide's own error, such as ErrNoSession: the view is sound,
// so the runner is kept.
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// brokerError is an error of decide's that is the broker's, not the
// caller's, such as a failed read of the log: the runner is dropped.
type brokerError struct{ error }

func (b brokerError) Unwrap() error { return b.error }

// append decides c's next events from its view and appends them (see
// views.Runner.Append), one call at a time per customer in this process.
// A runner stays stopped after any error other than decide's own, so it is
// then dropped and the next call starts a new one from the log.
func (s *Service) append(ctx context.Context, c eventlog.CustomerID, decide func(*View) ([]eventlog.Event, error)) error {
	s.mu.Lock()
	cl, ok := s.byCustomer[c]
	if !ok {
		cl = &customerLog{}
		s.byCustomer[c] = cl
	}
	s.mu.Unlock()

	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.r == nil {
		cl.r = views.New(s.store, c, NewView)
	}
	_, err := cl.r.Append(ctx, func(v *View) ([]eventlog.Event, error) {
		events, err := decide(v)
		var be brokerError
		if err != nil && !errors.As(err, &be) {
			return nil, refusal{err}
		}
		return events, err
	})
	var ref refusal
	if errors.As(err, &ref) {
		return ref.error
	}
	if err != nil {
		cl.r = nil
		return fmt.Errorf("blocker: record: %w", err)
	}
	return nil
}
