package main

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
)

// buckets of a histogram: each is 5% wider than the one before, from 0.05 ms,
// so that a day's calls take no more memory than a minute's.
const (
	bucketLeast = 0.05
	bucketStep  = 1.05
	buckets     = 400
)

// tally counts one operation's calls and how long they took.
type tally struct {
	Calls  int64 `json:"calls"`
	Errors int64 `json:"errors"`
	hist   [buckets]int64
	maxMS  float64
	// maxAt is when the slowest call began, since the run did.
	maxAt time.Duration
}

func (t *tally) add(ms float64, at time.Duration) {
	i := 0
	if ms > bucketLeast {
		i = int(min(math.Log(ms/bucketLeast)/math.Log(bucketStep)+1, buckets-1))
	}
	t.hist[i]++
	if ms > t.maxMS {
		t.maxMS, t.maxAt = ms, at
	}
}

// at is the time that share of the calls took less than, in milliseconds,
// never under the truth and at most 5% over it.
func (t *tally) at(share float64) float64 {
	var all, seen int64
	for _, n := range t.hist {
		all += n
	}
	if all == 0 {
		return 0
	}
	want := int64(math.Ceil(share * float64(all)))
	for i, n := range t.hist {
		if seen += n; seen >= want {
			return min(bucketLeast*math.Pow(bucketStep, float64(i)), t.maxMS)
		}
	}
	return t.maxMS
}

// book is what a run counts, for many goroutines at once.
type book struct {
	mu     sync.Mutex
	began  time.Time
	ops    map[string]*tally
	disk   tally
	errors map[string]int64
	queued map[string]int64
	rss    map[string][]sample
}

func newBook() *book {
	return &book{began: time.Now(), ops: map[string]*tally{}, errors: map[string]int64{}, queued: map[string]int64{}, rss: map[string][]sample{}}
}

// took counts a call of op that began at start, and its error by its text.
func (b *book) took(op string, start time.Time, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.ops[op]
	if t == nil {
		t = &tally{}
		b.ops[op] = t
	}
	t.Calls++
	if err != nil {
		t.Errors++
		if text := op + ": " + err.Error(); len(b.errors) < 50 || b.errors[text] > 0 {
			b.errors[text]++
		}
		return
	}
	t.add(float64(time.Since(start))/float64(time.Millisecond), start.Sub(b.began))
}

// wrote counts a write that the disk has kept, without a broker, that began
// at start.
func (b *book) wrote(start time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.disk.Calls++
	b.disk.add(float64(time.Since(start))/float64(time.Millisecond), start.Sub(b.began))
}

// queue counts a lease that waited for room, by the broker's reason.
func (b *book) queue(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queued[why]++
}

// sample is a broker's memory at one time.
type sample struct {
	at time.Duration // since the run began
	mb float64
}

func (b *book) memory(broker string, s sample) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rss[broker] = append(b.rss[broker], s)
}

// growth is how many megabytes an hour the memory grew by over the second
// half of the samples: the slope of the line that fits them best.
func growth(all []sample) float64 {
	half := all[len(all)/2:]
	if len(half) < 3 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	for _, s := range half {
		x := s.at.Hours()
		sx, sy, sxx, sxy = sx+x, sy+s.mb, sxx+x*x, sxy+x*s.mb
	}
	n := float64(len(half))
	if d := n*sxx - sx*sx; d > 0 {
		return (n*sxy - sx*sy) / d
	}
	return 0
}

// Report is what a run found.
type Report struct {
	Began  string               `json:"began"`
	Ran    string               `json:"ran"`
	What   string               `json:"what"`
	Agents int                  `json:"agents"`
	Events uint64               `json:"events"`
	Ops    map[string]opReport  `json:"operations"`
	Memory map[string]memReport `json:"memory"`
	// Disk is how long the machine's own disk took to keep a small write.
	// The broker answers a write only once the disk has kept it, so a time
	// over a target at the same moment as the disk's is the machine's.
	Disk   opReport         `json:"disk"`
	Errors map[string]int64 `json:"errors,omitempty"`
	// Queued is how many leases waited for room, by why. No target judges
	// it: it says how much room the machines had, not how the broker did.
	Queued   map[string]int64 `json:"queued,omitempty"`
	Failures []string         `json:"failures"`
	ran      time.Duration
}

type opReport struct {
	Calls  int64   `json:"calls"`
	Errors int64   `json:"errors"`
	P50    float64 `json:"p50_ms"`
	P99    float64 `json:"p99_ms"`
	Max    float64 `json:"max_ms"`
	MaxAt  string  `json:"max_at"`
}

type memReport struct {
	FirstMB         float64 `json:"first_mb"`
	LastMB          float64 `json:"last_mb"`
	MostMB          float64 `json:"most_mb"`
	GrowthMBPerHour float64 `json:"growth_mb_per_hour"`
}

// fill puts what b counted in r.
func (r *Report) fill(b *book) {
	b.mu.Lock()
	defer b.mu.Unlock()
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	r.Ops, r.Memory, r.Errors, r.Queued = map[string]opReport{}, map[string]memReport{}, maps.Clone(b.errors), maps.Clone(b.queued)
	report := func(t *tally) opReport {
		return opReport{Calls: t.Calls, Errors: t.Errors, P50: round(t.at(0.5)), P99: round(t.at(0.99)), Max: round(t.maxMS), MaxAt: t.maxAt.Round(time.Second).String()}
	}
	for op, t := range b.ops {
		r.Ops[op] = report(t)
	}
	r.Disk = report(&b.disk)
	for broker, all := range b.rss {
		m := memReport{FirstMB: round(all[0].mb), LastMB: round(all[len(all)-1].mb), GrowthMBPerHour: round(growth(all))}
		for _, s := range all {
			m.MostMB = max(m.MostMB, round(s.mb))
		}
		r.Memory[broker] = m
	}
}

// judge lists what in r misses t.
func (r *Report) judge(t Targets) {
	miss := func(format string, args ...any) { r.Failures = append(r.Failures, fmt.Sprintf(format, args...)) }
	var calls, failed int64
	for _, op := range slices.Sorted(maps.Keys(r.Ops)) {
		calls, failed = calls+r.Ops[op].Calls, failed+r.Ops[op].Errors
	}
	for _, op := range slices.Sorted(maps.Keys(t.Limits)) {
		switch o, limit := r.Ops[op], t.Limits[op]; {
		case o.Calls == o.Errors:
			miss("%s was never done", op)
		case o.P99 > limit:
			miss("%s: 99 of 100 took under %.1f ms, over the target's %.1f ms; the slowest %.1f ms at %s, and the disk's own slowest write %.1f ms at %s",
				op, o.P99, limit, o.Max, o.MaxAt, r.Disk.Max, r.Disk.MaxAt)
		}
	}
	if allowed := float64(calls) * t.ErrorsPerMillion / 1e6; float64(failed) > allowed {
		miss("%d of %d calls failed; the target allows %.1f", failed, calls, allowed)
	}
	for _, broker := range slices.Sorted(maps.Keys(r.Memory)) {
		m := r.Memory[broker]
		if m.MostMB > t.MemoryMB {
			miss("%s held %.0f MB, over the target's %.0f MB", broker, m.MostMB, t.MemoryMB)
		}
		if r.ran >= t.growthAfter() && m.GrowthMBPerHour > t.GrowthMBPerHour {
			miss("%s grew by %.1f MB an hour, over the target's %.1f", broker, m.GrowthMBPerHour, t.GrowthMBPerHour)
		}
	}
}
