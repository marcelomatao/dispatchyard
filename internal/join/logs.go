package join

import (
	"context"
	"errors"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Read catches customer c's view up with the log and calls fn with it.
func (s *Service) Read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return s.with(c, func(r *views.Runner[*View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return err
		}
		r.Read(func(v *View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}

// refusal is a decision's own error: the view is sound, so the runner is
// kept.
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

func (s *Service) append(ctx context.Context, c eventlog.CustomerID, decide func(*View) ([]eventlog.Event, error)) error {
	return s.with(c, func(r *views.Runner[*View]) error {
		_, err := r.Append(ctx, func(v *View) ([]eventlog.Event, error) {
			events, err := decide(v)
			if err != nil {
				return nil, refusal{err}
			}
			return events, nil
		})
		return err
	})
}

// with calls fn with c's runner, under its lock, and drops the runner when
// fn fails other than by a refusal, since a runner stays stopped then.
func (s *Service) with(c eventlog.CustomerID, fn func(r *views.Runner[*View]) error) error {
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
	err := fn(cv.r)
	var ref refusal
	if errors.As(err, &ref) {
		return ref.error
	}
	if err != nil {
		cv.r = nil
	}
	return err
}
