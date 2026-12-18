package blocker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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
}

// Raised is what Service.Raise did.
type Raised struct {
	// ID is the recorded blocker's id.
	ID string
}

// Service records the blockers agents raise, each in its caller's
// customer's log, once the blocker passes its checks. It decides from the
// log's head and appends after it (views.Runner.Append), so brokers sharing
// a log agree. It is safe for concurrent use.
type Service struct {
	store  eventlog.Store
	intake *Intake
	clock  func() time.Time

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
		store: store, intake: NewIntake(keys, clock), clock: clock,
		byCustomer: make(map[eventlog.CustomerID]*customerLog),
	}
}

// Raise checks input (ErrInvalid), masks and seals it, and records the
// blocker in the caller's customer's log when its session is a live one of
// the caller's agent: ErrNoSession or ErrStaleSession otherwise, and then
// nothing is recorded.
func (s *Service) Raise(ctx context.Context, caller Caller, input Input) (Raised, error) {
	b, e, err := s.intake.Raise(ctx, caller, input)
	if err != nil {
		return Raised{}, err
	}
	err = s.append(ctx, caller.Customer, func(v *View) ([]eventlog.Event, error) {
		if err := liveSession(v, caller.Agent, b.SessionID, b.RaisedAt); err != nil {
			return nil, err
		}
		return []eventlog.Event{e}, nil
	})
	if err != nil {
		return Raised{}, err
	}
	return Raised{ID: b.ID}, nil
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
		if err != nil {
			return nil, refusal{err}
		}
		return events, nil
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
