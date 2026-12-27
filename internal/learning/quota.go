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
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

const (
	// usageKept is how far back an account's reports count.
	usageKept = 24 * time.Hour
	// usageLeast is how long the reports must cover to learn a rate.
	usageLeast = time.Hour
	// rateMoves is how much of a quota's limit a change in its use of an
	// hour must be to be worth a new version.
	rateMoves = 0.01
)

// Quota learns how much of each account's quotas is used in an hour, from
// the accounts' reports of the last day. An account reports only what
// changed, so the time since its last report counts as one of no use.
type Quota struct {
	usage  *views.Logs[*usageView]
	values *learned.Service
	clock  func() time.Time
}

// NewQuota returns the loop on store.
func NewQuota(store eventlog.Store, clock func() time.Time) *Quota {
	if clock == nil {
		clock = time.Now
	}
	return &Quota{usage: views.NewLogs(store, func() *usageView { return &usageView{Samples: map[string][]sample{}} }),
		values: learned.NewService(store, clock), clock: clock}
}

// ReadLog is Reader's.
func (q *Quota) ReadLog(ctx context.Context, c eventlog.CustomerID) error {
	if err := q.usage.Read(ctx, c, func(*usageView) error { return nil }); err != nil {
		return fmt.Errorf("learning: read the accounts' reports: %w", err)
	}
	return readValues(ctx, c, q.values)
}

// Name is lease.QuotaLoop.
func (*Quota) Name() string { return lease.QuotaLoop }

// Learn is Loop's.
func (q *Quota) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	samples, at := map[string][]sample{}, q.clock()
	if err := q.usage.Read(ctx, c, func(v *usageView) error {
		for k, s := range v.Samples {
			samples[k] = slices.Clone(s)
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("quota: read the reports: %w", err)
	}
	var out []learned.New
	if err := q.values.Read(ctx, c, func(v *learned.View) {
		for _, k := range slices.Sorted(maps.Keys(samples)) {
			account, quota, _ := strings.Cut(k, "\x00")
			known, _ := v.Of(lease.QuotaLoop, lease.RateOf(account, quota)...)
			ss := slices.DeleteFunc(samples[k], func(s sample) bool { return !s.At.After(known.RolledBackAt) })
			rate, over, ok := rateOf(ss, at)
			if !ok {
				continue
			}
			var was lease.Rate
			if now, ok := known.Now(); ok && json.Unmarshal(now.Data, &was) == nil &&
				math.Abs(was.AnHour-rate) < rateMoves*float64(ss[len(ss)-1].Limit) && (rate > 0 || was.AnHour == 0) {
				continue
			}
			out = append(out, learned.New{Of: lease.RateOf(account, quota), Data: lease.Rate{AnHour: rate}, Runs: len(ss), After: known.Last,
				RolledBackAt: known.RolledBackAt, Why: fmt.Sprintf("what the account's reports of the last %.0f hours used", over.Hours())})
		}
	}); err != nil {
		return 0, fmt.Errorf("quota: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return q.values.Put(ctx, c, lease.QuotaLoop, out)
}

// rateOf is how much of a quota was used in an hour in the time up to now that
// its reports ss, in order, cover, a day at most, and how long that is. ok is
// false until there are enough: a whole day, or MinRuns over usageLeast.
func rateOf(ss []sample, now time.Time) (rate float64, over time.Duration, ok bool) {
	ss = lastDay(ss, now)
	if len(ss) == 0 {
		return 0, 0, false
	}
	over = min(now.Sub(ss[0].At), usageKept)
	if over < usageKept && (len(ss) < MinRuns || over < usageLeast) {
		return 0, 0, false
	}
	used := 0.0
	for i, s := range ss[1:] {
		before := ss[i]
		switch {
		case !before.ResetsAt.After(s.At) || s.Used < before.Used:
			used += float64(s.Used) // the quota reset between the two
		default:
			used += float64(s.Used - before.Used)
		}
	}
	return math.Round(used/over.Hours()*100) / 100, over, true
}

// lastDay is ss without the reports older than a day at now but the last of
// them, which says what was used when the day began.
func lastDay(ss []sample, now time.Time) []sample {
	i := 0
	for i+1 < len(ss) && now.Sub(ss[i+1].At) >= usageKept {
		i++
	}
	return ss[i:]
}

// sample is one report of a quota.
type sample struct {
	At       time.Time `json:"at"`
	ResetsAt time.Time `json:"resets_at"`
	Used     uint64    `json:"used"`
	Limit    uint64    `json:"limit"`
}

// usageView keeps the last day's reports of each quota and the one before
// them, by account and quota, oldest first. It is a views.View.
type usageView struct {
	Samples map[string][]sample `json:"samples"`
}

// Apply is views.View's.
func (v *usageView) Apply(e eventlog.Event) error {
	if e.Type != resource.TypeAccountReported {
		return nil
	}
	var a resource.Account
	if err := json.Unmarshal(e.Data, &a); err != nil {
		return fmt.Errorf("learning: an account's report at %d: %w", e.Seq, err)
	}
	if a.Gone {
		maps.DeleteFunc(v.Samples, func(k string, _ []sample) bool { return strings.HasPrefix(k, a.Name+"\x00") })
	}
	for _, q := range a.Quotas {
		k := a.Name + "\x00" + q.Name
		ss := append(v.Samples[k], sample{At: e.Time.UTC(), ResetsAt: q.ResetsAt, Used: q.Used, Limit: q.Limit})
		v.Samples[k] = lastDay(ss, e.Time)
	}
	return nil
}

// Snapshot is views.View's.
func (v *usageView) Snapshot() ([]byte, error) { return json.Marshal(v) }

// Restore is views.View's.
func (v *usageView) Restore(b []byte) error {
	next := usageView{Samples: map[string][]sample{}}
	if err := json.Unmarshal(b, &next); err != nil {
		return fmt.Errorf("learning: restore: %w", err)
	}
	*v = next
	return nil
}
