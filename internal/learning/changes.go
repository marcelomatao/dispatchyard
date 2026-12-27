package learning

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const (
	// changesLeast is how many claimed changes of a class it takes to say
	// what is usual for it.
	changesLeast = 20
	// recentChanges is how many of the latest count.
	recentChanges = 200
)

// Changes learns how large the changes of each class of task are, in each
// repository, from what agents claim at release.
type Changes struct {
	leases *lease.Service
	values *learned.Service
}

// NewChanges returns the loop on store.
func NewChanges(store eventlog.Store, clock func() time.Time) *Changes {
	return &Changes{leases: lease.NewService(store, lease.Options{Clock: clock}), values: learned.NewService(store, clock)}
}

// Name is lease.ChangesLoop.
func (*Changes) Name() string { return lease.ChangesLoop }

// ReadLog is Reader's.
func (l *Changes) ReadLog(ctx context.Context, c eventlog.CustomerID) error {
	return readLog(ctx, c, l.leases, l.values)
}

// change is one claimed change.
type change struct {
	at       time.Time
	lines    uint64
	accepted bool
}

// Learn is Loop's.
func (l *Changes) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	changes := map[string][]change{} // by what a value is about
	if err := l.leases.Read(ctx, c, func(v *lease.View) {
		for _, x := range v.Leases() {
			if x.Change == nil {
				continue
			}
			if lines, ok := x.Change.Lines(); ok && lines > 0 {
				k := strings.Join(lease.UsualOf(x.Step), "\x00")
				changes[k] = append(changes[k], change{at: x.MovedAt, lines: lines, accepted: x.Outcome == lease.Succeeded})
			}
		}
	}); err != nil {
		return 0, fmt.Errorf("changes: read the leases: %w", err)
	}
	var out []learned.New
	if err := l.values.Read(ctx, c, func(v *learned.View) {
		for _, k := range slices.Sorted(maps.Keys(changes)) {
			of := strings.Split(k, "\x00")
			known, _ := v.Of(lease.ChangesLoop, of...)
			cs := slices.DeleteFunc(changes[k], func(c change) bool { return !c.at.After(known.RolledBackAt) })
			slices.SortStableFunc(cs, func(a, b change) int { return a.at.Compare(b.at) })
			cs = cs[max(0, len(cs)-recentChanges):]
			if len(cs) < changesLeast {
				continue
			}
			u := usual(cs)
			var was lease.ChangeUsual
			if now, ok := known.Now(); ok && json.Unmarshal(now.Data, &was) == nil && near(was.Median, u.Median) && near(was.P95, u.P95) &&
				near(was.PerAccepted, u.PerAccepted) {
				continue
			}
			out = append(out, learned.New{Of: of, Data: u, Runs: len(cs), After: known.Last, RolledBackAt: known.RolledBackAt,
				Why: fmt.Sprintf("the last %d changes that agents gave the size of", len(cs))})
		}
	}); err != nil {
		return 0, fmt.Errorf("changes: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return l.values.Put(ctx, c, lease.ChangesLoop, out)
}

func usual(cs []change) lease.ChangeUsual {
	lines, accepted, forAccepted := make([]uint64, len(cs)), 0, 0.0
	for i, c := range cs {
		lines[i] = c.lines
		if c.accepted {
			accepted++
			forAccepted += float64(c.lines)
		}
	}
	slices.Sort(lines)
	u := lease.ChangeUsual{Median: lines[len(lines)/2], P95: p95Of(lines)}
	if accepted > 0 {
		u.PerAccepted = math.MaxUint64
		if each := forAccepted / float64(accepted); each < math.MaxUint64 {
			u.PerAccepted = uint64(each)
		}
	}
	return u
}
