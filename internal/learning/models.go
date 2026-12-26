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
	// recentCalls is how many of a model's latest calls of a class count.
	recentCalls = 200
	// recordGrows is how much larger a record must be for a new version,
	// and recordMoves how far its share of failures must move.
	recordGrows = 1.1
	recordMoves = 0.05
)

// Models learns how the calls of each class of task went on each model that
// the broker chose for them.
type Models struct {
	leases *lease.Service
	values *learned.Service
}

// NewModels returns the loop on store.
func NewModels(store eventlog.Store, clock func() time.Time) *Models {
	return &Models{leases: lease.NewService(store, lease.Options{Clock: clock}), values: learned.NewService(store, clock)}
}

// Name is lease.ModelsLoop.
func (*Models) Name() string { return lease.ModelsLoop }

// call is how one call went.
type call struct {
	at     time.Time
	failed bool
}

// Learn is Loop's.
func (m *Models) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	calls := map[string][]call{} // by what a record is about
	if err := m.leases.Read(ctx, c, func(v *lease.View) {
		for _, l := range v.Leases() {
			if l.Model != "" && l.Outcome != "" {
				k := strings.Join(lease.RecordOf(l.Step.TaskClass, l.Account, l.Model), "\x00")
				calls[k] = append(calls[k], call{at: l.EndedAt, failed: l.Outcome == lease.Failed})
			}
		}
	}); err != nil {
		return 0, fmt.Errorf("models: read the leases: %w", err)
	}
	var out []learned.New
	if err := m.values.Read(ctx, c, func(v *learned.View) {
		for _, k := range slices.Sorted(maps.Keys(calls)) {
			of := strings.Split(k, "\x00")
			known, _ := v.Of(lease.ModelsLoop, of...)
			cs := slices.DeleteFunc(calls[k], func(c call) bool { return !c.at.After(known.RolledBackAt) })
			slices.SortStableFunc(cs, func(a, b call) int { return a.at.Compare(b.at) })
			cs = cs[max(0, len(cs)-recentCalls):]
			var r lease.Record
			for _, c := range cs {
				if c.failed {
					r.Failed++
				} else {
					r.Succeeded++
				}
			}
			var was lease.Record
			if now, ok := known.Now(); len(cs) == 0 || ok && json.Unmarshal(now.Data, &was) == nil && !newer(was, r) {
				continue
			}
			out = append(out, learned.New{Of: of, Data: r, Runs: len(cs), After: known.Last, RolledBackAt: known.RolledBackAt,
				Why: fmt.Sprintf("how the last %d calls that said so went", len(cs))})
		}
	}); err != nil {
		return 0, fmt.Errorf("models: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return m.values.Put(ctx, c, lease.ModelsLoop, out)
}

// newer reports whether r says enough more than was.
func newer(was, r lease.Record) bool {
	before, now := was.Succeeded+was.Failed, r.Succeeded+r.Failed
	return now >= before*recordGrows && now > before || math.Abs(was.Failed/before-r.Failed/now) >= recordMoves
}
