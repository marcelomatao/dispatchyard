// Package replay runs the learning loops over a recorded log, as if they had
// been running while it was written, and compares what they would have
// chosen with the fixed values: the floors, the machine with the most memory
// left, and the team's own evaluation of the models. It reads the log and
// writes nothing to it.
//
// A choice is made only with what was learned before it, so no run is judged
// by a value learned from itself. What a run did is known only as it really
// ran, so a choice of machine or model is judged by the runs that happened
// to go where it would have sent them.
package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/learning"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const (
	// Enough is how many runs a comparison takes to say anything.
	Enough = 30
	// batches is how many times at most the loops learn in one replay.
	batches = 500
	// leastEvery is the least time of the log between two batches.
	leastEvery = 5 * time.Minute
	// page is how many events are read at a time.
	page = 1000
)

// ErrEmpty is returned for a log with no events.
var ErrEmpty = errors.New("replay: the log is empty")

// Report is what a replay of one customer's log found.
type Report struct {
	Customer eventlog.CustomerID
	Events   int
	From, To time.Time
	Sizes    []Sizes
	Places   []Places
	Models   []Models
	Quotas   []Quota
	Waits    Waits
	Changes  []Changes
}

// Options configure Run.
type Options struct {
	// Policy is the lease policy to compare with: its floors and its models.
	// One with no floors is lease.DefaultPolicy.
	Policy lease.Policy
}

// Run replays customer c's log in store.
func Run(ctx context.Context, store eventlog.Store, c eventlog.CustomerID, o Options) (Report, error) {
	events, err := readAll(ctx, store, c)
	if err != nil {
		return Report{}, err
	}
	if len(o.Policy.Floors) == 0 {
		o.Policy = lease.DefaultPolicy()
	}
	r := newRun(c, o.Policy)
	first, last := events[0].Time, events[len(events)-1].Time
	every := max(leastEvery, last.Sub(first)/batches)
	next := first.Add(every)
	for _, e := range events {
		if e.Type == learned.LearnedType || e.Type == learned.RolledBackType {
			continue // the replay learns for itself
		}
		if !e.Time.Before(next) {
			if err := r.learn(ctx, e.Time); err != nil {
				return Report{}, err
			}
			next = e.Time.Add(every)
		}
		switch e.Type {
		case lease.TypeGranted:
			err = r.judge(ctx, e)
		case lease.TypeChangeClaimed:
			err = r.mark(ctx, e)
		}
		if err != nil {
			return Report{}, err
		}
		if err := r.quotas.see(ctx, r, e); err != nil {
			return Report{}, err
		}
		r.pending = append(r.pending, e)
	}
	out, err := r.report(ctx)
	out.Events, out.From, out.To = len(events), first, last
	return out, err
}

func readAll(ctx context.Context, store eventlog.Store, c eventlog.CustomerID) ([]eventlog.Event, error) {
	var all []eventlog.Event
	for {
		got, err := store.Read(ctx, c, uint64(len(all))+1, page)
		if err != nil {
			return nil, fmt.Errorf("replay: read the log: %w", err)
		}
		all = append(all, got...)
		if len(got) < page {
			break
		}
	}
	if len(all) == 0 {
		return nil, ErrEmpty
	}
	return all, nil
}

// judged is a granted lease with what both policies would have answered.
type judged struct{ fixed, learned lease.Would }

// run is a replay under way: its own copy of the log so far, sealed anew
// because what the replay learned is in it too, and one service for each
// policy on it.
type run struct {
	customer       eventlog.CustomerID
	now            time.Time
	policy         lease.Policy
	log            *memory.Store
	pending        []eventlog.Event
	fixed, learned *lease.Service
	values         *learned.Service
	loops          []learning.Loop
	judged         map[string]judged
	marked         map[string]bool // leases whose change would be marked
	quotas         quotas
}

func newRun(c eventlog.CustomerID, p lease.Policy) *run {
	r := &run{customer: c, policy: p, log: memory.New(), judged: map[string]judged{}, marked: map[string]bool{}, quotas: newQuotas()}
	clock := func() time.Time { return r.now }
	fixed, all := p, p
	fixed.LearnedSizes, fixed.LearnedPlacement, fixed.LearnedQuota = nil, nil, false
	all.LearnedSizes, all.LearnedPlacement, all.LearnedQuota = nil, nil, true
	for kind, floor := range p.Floors {
		if floor.MemoryBytes > 0 {
			all.LearnedSizes, all.LearnedPlacement = append(all.LearnedSizes, kind), append(all.LearnedPlacement, kind)
		}
	}
	fixed.Models, all.Models = maps.Clone(p.Models), maps.Clone(p.Models)
	for class, m := range p.Models {
		m.Explore, m.Learn = 0, false // each side's best choice is compared
		fixed.Models[class] = m
		m.Learn = true
		all.Models[class] = m
	}
	r.fixed = lease.NewService(r.log, lease.Options{Clock: clock, Policy: fixed, KeepAll: true})
	r.learned = lease.NewService(r.log, lease.Options{Clock: clock, Policy: all, KeepAll: true})
	r.values = learned.NewService(r.log, clock)
	r.loops = learning.All(r.log, clock, p)
	return r
}

// flush copies what was read so far to the replay's own log.
func (r *run) flush(ctx context.Context) error {
	if len(r.pending) == 0 {
		return nil
	}
	head, err := r.log.Head(ctx, r.customer)
	if err != nil {
		return fmt.Errorf("replay: %w", err)
	}
	after := head
	for i, e := range r.pending {
		r.pending[i] = e.Seal(head)
		head = r.pending[i].Anchor()
	}
	if err := r.log.Append(ctx, after, r.pending); err != nil {
		return fmt.Errorf("replay: copy the log: %w", err)
	}
	r.pending = r.pending[:0]
	return nil
}

// learn runs one batch of every loop, on the log before at.
func (r *run) learn(ctx context.Context, at time.Time) error {
	if err := r.flush(ctx); err != nil {
		return err
	}
	r.now = at
	for _, l := range r.loops {
		if _, err := l.Learn(ctx, r.customer); err != nil {
			return fmt.Errorf("replay: learn %s: %w", l.Name(), err)
		}
	}
	return nil
}

// judge asks both policies what they would answer for the lease that e
// grants, as things stood just before.
func (r *run) judge(ctx context.Context, e eventlog.Event) error {
	var d struct {
		LeaseID string `json:"lease_id"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil {
		return fmt.Errorf("replay: the grant at %d: %w", e.Seq, err)
	}
	if err := r.flush(ctx); err != nil {
		return err
	}
	var j judged
	known := true
	for of, s := range map[*lease.Would]*lease.Service{&j.fixed: r.fixed, &j.learned: r.learned} {
		if err := s.Read(ctx, r.customer, func(v *lease.View) {
			w, ok := v.Would(d.LeaseID, e.Time)
			*of, known = w, known && ok
		}); err != nil {
			return fmt.Errorf("replay: %w", err)
		}
	}
	if known {
		r.judged[d.LeaseID] = j
	}
	return nil
}

// mark notes whether the change that e claims would be marked.
func (r *run) mark(ctx context.Context, e eventlog.Event) error {
	var d struct {
		LeaseID string       `json:"lease_id"`
		Change  lease.Change `json:"change"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil {
		return fmt.Errorf("replay: the change at %d: %w", e.Seq, err)
	}
	if err := r.flush(ctx); err != nil {
		return err
	}
	if err := r.learned.Read(ctx, r.customer, func(v *lease.View) { r.marked[d.LeaseID] = v.OverUsual(d.LeaseID, d.Change) }); err != nil {
		return fmt.Errorf("replay: %w", err)
	}
	return nil
}

// report compares what the policies chose with how the steps went.
func (r *run) report(ctx context.Context) (Report, error) {
	out := Report{Customer: r.customer}
	if err := r.flush(ctx); err != nil {
		return out, err
	}
	var leases []lease.Lease
	if err := r.fixed.Read(ctx, r.customer, func(v *lease.View) { leases = v.Leases() }); err != nil {
		return out, fmt.Errorf("replay: %w", err)
	}
	out.Sizes = r.sizes(leases)
	out.Places = r.places(leases)
	out.Models = r.models(leases)
	out.Quotas = r.quotas.report()
	out.Waits = r.waits(leases)
	out.Changes = r.changes(leases)
	return out, nil
}

// byName returns m's values in the order of its keys.
func byName[V any](m map[string]*V) []V {
	out := make([]V, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, *m[k])
	}
	return out
}

// at returns m's value at k, a new one the first time.
func at[V any](m map[string]*V, k string) *V {
	if m[k] == nil {
		m[k] = new(V)
	}
	return m[k]
}

// quotas follows the accounts' quotas from one reset to the next.
type quotas struct {
	open map[string]*window
	done map[string]*Quota
}

// window is a quota between two resets.
type window struct {
	account, quota string
	resets         time.Time
	left           float64   // the share left when last reported
	forecasts      []float64 // of the share left at the reset
}

func newQuotas() quotas { return quotas{open: map[string]*window{}, done: map[string]*Quota{}} }

// see follows an account's report: it closes the windows that reset since,
// and forecasts for the open ones with what was learned so far.
func (q *quotas) see(ctx context.Context, r *run, e eventlog.Event) error {
	if e.Type != resource.TypeAccountReported {
		return nil
	}
	var a resource.Account
	if err := json.Unmarshal(e.Data, &a); err != nil {
		return fmt.Errorf("replay: the account's report at %d: %w", e.Seq, err)
	}
	for _, now := range a.Quotas {
		if now.Limit == 0 || !e.Time.Before(now.ResetsAt) {
			continue
		}
		k := a.Name + "\x00" + now.Name
		w := q.open[k]
		if w == nil || !w.resets.After(e.Time) {
			q.close(k)
			w = &window{account: a.Name, quota: now.Name}
			q.open[k] = w
		}
		w.resets, w.left = now.ResetsAt, float64(now.Room())/float64(now.Limit)
		if err := r.learned.Read(ctx, r.customer, func(v *lease.View) {
			if spare, ok := v.Forecast(a.Name, now, e.Time); ok {
				w.forecasts = append(w.forecasts, min(max(spare, 0), 1))
			}
		}); err != nil {
			return fmt.Errorf("replay: %w", err)
		}
	}
	return nil
}

// close counts the window at k, whose quota has reset.
func (q *quotas) close(k string) {
	w := q.open[k]
	if w == nil {
		return
	}
	d := at(q.done, k)
	d.Account, d.Quota = w.account, w.quota
	d.Resets++
	d.left += w.left
	for _, f := range w.forecasts {
		d.Forecasts++
		d.off += max(f-w.left, w.left-f)
	}
	delete(q.open, k)
}

func (q *quotas) report() []Quota {
	out := byName(q.done)
	for i, d := range out {
		out[i].Left = d.left / float64(d.Resets)
		if d.Forecasts > 0 {
			out[i].Off = d.off / float64(d.Forecasts)
		}
	}
	return out
}
