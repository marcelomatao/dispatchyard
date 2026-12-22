package resource

import (
	"context"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Service records reports of each customer's machines and model accounts
// in the log and reads them back, keeping one view per customer. It is
// safe for concurrent use.
type Service struct {
	store eventlog.Store
	now   func() time.Time

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerView
}

type customerView struct {
	mu sync.Mutex // held while the runner is used
	r  *views.Runner[*View]
}

// NewService returns a Service on store, whose reports are dated by clock;
// nil means time.Now.
func NewService(store eventlog.Store, clock func() time.Time) *Service {
	if clock == nil {
		clock = time.Now
	}
	return &Service{store: store, now: clock, byCustomer: make(map[eventlog.CustomerID]*customerView)}
}

// ReportMachine records m as machine m.Name's room in customer c's log, by
// actor, at now. A report that cannot be true is refused with ErrInvalid,
// and nothing is recorded.
func (s *Service) ReportMachine(ctx context.Context, c eventlog.CustomerID, actor string, m Machine) error {
	e, err := MachineReported(c, actor, m, s.now())
	if err != nil {
		return err
	}
	return s.append(ctx, c, e)
}

// ReportAccount records a as model account a.Name's room in customer c's
// log, by actor, at now. A report that cannot be true is refused with
// ErrInvalid, and nothing is recorded.
func (s *Service) ReportAccount(ctx context.Context, c eventlog.CustomerID, actor string, a Account) error {
	e, err := AccountReported(c, actor, a, s.now())
	if err != nil {
		return err
	}
	return s.append(ctx, c, e)
}

func (s *Service) append(ctx context.Context, c eventlog.CustomerID, e eventlog.Event) error {
	return s.with(c, func(r *views.Runner[*View]) error {
		_, err := r.Append(ctx, func(*View) ([]eventlog.Event, error) { return []eventlog.Event{e}, nil })
		return err
	})
}

// Read catches customer c's view up with the log and calls fn with it. fn
// must not keep the view or change it. A failed read leaves nothing
// stopped: the next one starts over from the log.
func (s *Service) Read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return s.with(c, func(r *views.Runner[*View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return err
		}
		r.Read(func(v *View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}

// with calls fn with c's runner, under its lock, and drops the runner when
// fn fails, since a runner stays stopped after any error.
func (s *Service) with(c eventlog.CustomerID, fn func(*views.Runner[*View]) error) error {
	s.mu.Lock()
	cv, ok := s.byCustomer[c]
	if !ok {
		cv = &customerView{}
		s.byCustomer[c] = cv
	}
	s.mu.Unlock()

	cv.mu.Lock()
	defer cv.mu.Unlock()
	if cv.r == nil {
		cv.r = views.New(s.store, c, NewView)
	}
	if err := fn(cv.r); err != nil {
		cv.r = nil
		return err
	}
	return nil
}
