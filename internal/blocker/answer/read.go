package answer

import (
	"context"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// ErrNotAnswered is returned by Recorded and Reverse for a blocker that has
// no answer yet.
var ErrNotAnswered = errors.New("answer: the blocker has no answer yet")

// Blockers returns customer c's raised blockers, answered ones too, by
// their clear fields, in the order they were raised, as the log holds them
// now. It opens nothing sealed.
func (s *Service) Blockers(ctx context.Context, c eventlog.CustomerID) ([]blocker.Status, error) {
	var out []blocker.Status
	err := s.read(ctx, c, func(v *blocker.View) { out = v.Blockers() })
	return out, err
}

// Blocker returns customer c's blocker id, opened for a reader of c, and
// what the view knows of it. It returns ErrNoBlocker when c has no such
// blocker, and the sealing package's errors, such as
// sealing.ErrKeyDestroyed, when its content does not open.
func (s *Service) Blocker(ctx context.Context, c eventlog.CustomerID, id string) (blocker.Blocker, blocker.Status, error) {
	st, err := s.find(ctx, c, id)
	if err != nil {
		return blocker.Blocker{}, blocker.Status{}, err
	}
	b, err := s.openBlocker(ctx, c, st.Seq)
	if err != nil {
		return blocker.Blocker{}, blocker.Status{}, err
	}
	return b, st, nil
}

// Recorded returns the answer to customer c's blocker id as it stands,
// opened for a reader of c, with its reason. It returns ErrNoBlocker when c has no
// such blocker and ErrNotAnswered when it has no answer yet. It does not
// check the signature: the broker recorded only what it signed.
func (s *Service) Recorded(ctx context.Context, c eventlog.CustomerID, id string) (Recorded, error) {
	st, err := s.find(ctx, c, id)
	if err != nil {
		return Recorded{}, err
	}
	if st.AnswerSeq == 0 {
		return Recorded{}, ErrNotAnswered
	}
	e, err := s.logs.event(ctx, c, st.AnswerSeq)
	if err != nil {
		return Recorded{}, err
	}
	return Open(ctx, s.keys, c, e)
}

// find returns what c's view, caught up with the log, knows of blocker id.
func (s *Service) find(ctx context.Context, c eventlog.CustomerID, id string) (blocker.Status, error) {
	var (
		st blocker.Status
		ok bool
	)
	if err := s.read(ctx, c, func(v *blocker.View) { st, ok = v.Blocker(id) }); err != nil {
		return blocker.Status{}, err
	}
	if !ok {
		return blocker.Status{}, ErrNoBlocker
	}
	return st, nil
}

// read calls fn with c's view, caught up with the log.
func (s *Service) read(ctx context.Context, c eventlog.CustomerID, fn func(*blocker.View)) error {
	return s.logs.use(c, func(r *views.Runner[*blocker.View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return fmt.Errorf("answer: read the log: %w", err)
		}
		r.Read(func(v *blocker.View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}
