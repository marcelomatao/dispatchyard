package learned

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// MaxWhy is the longest reason of a value, in bytes; a longer one is cut.
const MaxWhy = 300

var (
	// ErrForbidden is a rollback by someone who may not make it.
	ErrForbidden = errors.New("learned: only an admin rolls a learned value back")
	// ErrNotNow is a rollback of a version that is not in force.
	ErrNotNow = errors.New("learned: that version is not in force")
	// ErrInvalid is a value that cannot be kept.
	ErrInvalid = errors.New("learned: invalid value")
)

// New is a value to put in force: Data, its JSON, about Of, learned from
// Runs runs. After is the last version there was when the loop read the log
// (Learned.Last, or 0): when there is another by now, the loop learned from
// what no longer holds, and the value is left out.
type New struct {
	Of    []string
	Data  any
	Runs  int
	Why   string
	After int
	// RolledBackAt is Learned.RolledBackAt as the loop read it; a rollback
	// since leaves the value out too.
	RolledBackAt time.Time
}

// Service keeps the learned values in each customer's log. It is safe for
// concurrent use.
type Service struct {
	logs  *views.Logs[*View]
	clock func() time.Time
}

// NewService returns a Service on store. A nil clock means time.Now.
func NewService(store eventlog.Store, clock func() time.Time) *Service {
	if clock == nil {
		clock = time.Now
	}
	return &Service{logs: views.NewLogs(store, NewView), clock: clock}
}

// Put puts loop's values in force for customer c, in one change to the log,
// and returns how many: those that something changed meanwhile are left out.
func (s *Service) Put(ctx context.Context, c eventlog.CustomerID, loop string, vs []New) (int, error) {
	encoded, seen := make([]json.RawMessage, len(vs)), map[string]bool{}
	for i, n := range vs {
		k := key(loop, n.Of)
		if seen[k] {
			return 0, fmt.Errorf("%w: two values of %q about %q", ErrInvalid, loop, n.Of)
		}
		seen[k] = true
		b, err := json.Marshal(n.Data)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if loop == "" || len(n.Of) == 0 || n.Runs < 1 || slices.ContainsFunc(n.Of, func(s string) bool { return strings.Contains(s, "\x00") }) {
			return 0, fmt.Errorf("%w: a value of %q about %q from %d runs", ErrInvalid, loop, n.Of, n.Runs)
		}
		encoded[i] = b
	}
	put := 0
	err := s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		var out []eventlog.Event
		for i, n := range vs {
			l, _ := v.Of(loop, n.Of...)
			if l.Last != n.After || !l.RolledBackAt.Equal(n.RolledBackAt) {
				continue
			}
			e, err := newEvent(c, LearnedType, loop, "", eventData{Of: n.Of, Version: l.Last + 1, Value: encoded[i], Runs: n.Runs,
				Why: cut(n.Why)}, s.clock())
			if err != nil {
				return nil, views.Refusal(err)
			}
			out = append(out, e)
		}
		put = len(out)
		return out, nil
	})
	if err != nil {
		return 0, err
	}
	return put, nil
}

func cut(s string) string {
	if len(s) <= MaxWhy {
		return s
	}
	n := MaxWhy
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// RollBack takes version n of what loop learned about of out of force, by an
// admin, and puts the version before it back, or none. ErrNotNow is any
// other version than the one in force.
func (s *Service) RollBack(ctx context.Context, by role.Identity, c eventlog.CustomerID, loop string, of []string, n int) error {
	if !by.Has(role.Admin) || by.Name == "" {
		return ErrForbidden
	}
	return s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, _ := v.Of(loop, of...)
		if now, ok := l.Now(); !ok || now.Version != n {
			return nil, views.Refusal(ErrNotNow)
		}
		e, err := newEvent(c, RolledBackType, loop, by.Name, eventData{Of: of, Version: n}, s.clock())
		if err != nil {
			return nil, views.Refusal(err)
		}
		return []eventlog.Event{e}, nil
	})
}

// Read catches customer c's values up with the log and calls fn with them.
// fn must not keep the view or change it.
func (s *Service) Read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return s.logs.Read(ctx, c, func(v *View) error { fn(v); return nil })
}
