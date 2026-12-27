// Package memory is an in-memory eventlog.Store, for unit tests and for
// trying the broker out. It keeps nothing after the process ends.
package memory

import (
	"context"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Store is an in-memory eventlog.Store. The zero value is not usable; use New.
type Store struct {
	mu     sync.Mutex
	logs   map[eventlog.CustomerID][]eventlog.Event
	notify chan struct{} // closed and replaced on every append
}

var _ eventlog.Importer = (*Store)(nil)

// New returns an empty store.
func New() *Store {
	return &Store{logs: make(map[eventlog.CustomerID][]eventlog.Event), notify: make(chan struct{})}
}

// Append implements eventlog.Store.
func (s *Store) Append(_ context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	if err := eventlog.CheckBatch(after, events); err != nil {
		return err
	}
	c := events[0].Customer
	s.mu.Lock()
	defer s.mu.Unlock()
	if head := headOf(s.logs[c]); head != after {
		return fmt.Errorf("%w: head of %s is seq %d", eventlog.ErrConflict, c, head.Seq)
	}
	s.logs[c] = appendCopies(s.logs[c], events)
	s.wake()
	return nil
}

// Import implements eventlog.Importer.
func (s *Store) Import(_ context.Context, c eventlog.CustomerID, fill func(add func([]eventlog.Event) error) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if head := headOf(s.logs[c]); head.Seq != 0 {
		return fmt.Errorf("%w: head of %s is seq %d", eventlog.ErrConflict, c, head.Seq)
	}
	var log []eventlog.Event
	if err := fill(func(events []eventlog.Event) error {
		if err := eventlog.CheckImport(c, headOf(log), events); err != nil {
			return err
		}
		log = appendCopies(log, events)
		return nil
	}); err != nil {
		return err
	}
	s.logs[c] = log
	s.wake()
	return nil
}

// appendCopies appends events to log, with data of its own.
func appendCopies(log, events []eventlog.Event) []eventlog.Event {
	for _, e := range events {
		e.Data = append([]byte(nil), e.Data...)
		if len(e.Data) == 0 {
			e.Data = nil
		}
		log = append(log, e)
	}
	return log
}

// wake ends the waits for new events. s.mu is held.
func (s *Store) wake() {
	close(s.notify)
	s.notify = make(chan struct{})
}

// Read implements eventlog.Store.
func (s *Store) Read(_ context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("%w: read limit %d", eventlog.ErrInvalid, limit)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	log := s.logs[c]
	if from == 0 {
		from = 1
	}
	if from > uint64(len(log)) {
		return nil, nil
	}
	end := min(from-1+uint64(limit), uint64(len(log)))
	out := make([]eventlog.Event, 0, end-(from-1))
	for _, e := range log[from-1 : end] {
		e.Data = append([]byte(nil), e.Data...)
		if len(e.Data) == 0 {
			e.Data = nil
		}
		out = append(out, e)
	}
	return out, nil
}

// Head implements eventlog.Store.
func (s *Store) Head(_ context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return headOf(s.logs[c]), nil
}

// Wait implements eventlog.Store.
func (s *Store) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	for {
		s.mu.Lock()
		ready, notify := uint64(len(s.logs[c])) > after, s.notify
		s.mu.Unlock()
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-notify:
		}
	}
}

func headOf(log []eventlog.Event) eventlog.Anchor {
	if len(log) == 0 {
		return eventlog.Anchor{}
	}
	return log[len(log)-1].Anchor()
}
