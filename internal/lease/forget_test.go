package lease

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// rareRuns is how often the tests' rare step runs.
const rareRuns = 20

// applyRun applies to v the life of a lease for command, released at at.
func applyRun(t *testing.T, v *View, id, command string, at time.Time) {
	t.Helper()
	step := testStep()
	step.Command = command
	applyAll(t, v, append([]eventlog.Event{requested(buildBot(), id, step, Amounts{}, "", at)},
		moveEvent(id, Granted, at), moveEvent(id, Running, at), moveEvent(id, Released, at)))
}

// However many leases a log has, a view holds the open ones, the latest
// released and the latest of each step, and every view of the log the same.
func TestViewForgetsOldReleasedLeases(t *testing.T) {
	v, w := NewView(), NewView()
	at := t0
	run := func(id, command string) {
		at = at.Add(time.Second)
		applyRun(t, v, id, command, at)
		applyRun(t, w, id, command, at)
	}
	applyAll(t, v, path("open", Running))
	applyAll(t, w, path("open", Running))
	for i := range rareRuns {
		run("rare-"+strconv.Itoa(i), "make release")
	}
	const n = 5 * (keptLatest + keptSlack)
	for i := range n {
		run("often-"+strconv.Itoa(i), "make test")
		if i == n/2 { // one of them starts again from a snapshot
			b, err := w.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if w = NewView(); w.Restore(b) != nil {
				t.Fatal("restore")
			}
		}
	}
	held := v.Leases()
	if len(held) > keptLatest+keptPerStep+keptSlack+rareRuns+1 {
		t.Errorf("the view holds %d leases", len(held))
	}
	if got := v.Forgotten() + len(held); got != n+rareRuns+1 {
		t.Errorf("held and forgotten are %d, want %d", got, n+rareRuns+1)
	}
	for _, id := range []string{"open", "rare-0", "often-" + strconv.Itoa(n-keptLatest)} {
		if _, ok := v.Lease(id); !ok {
			t.Errorf("lease %s was forgotten", id)
		}
	}
	if _, ok := v.Lease("often-0"); ok {
		t.Error("the oldest lease of the busiest step was kept")
	}
	if len(v.Open()) != 1 {
		t.Errorf("open leases: %+v", v.Open())
	}
	if !reflect.DeepEqual(held, w.Leases()) || v.Forgotten() != w.Forgotten() {
		t.Error("a view restored from a snapshot holds other leases")
	}

	// What an older broker still says of a forgotten lease is no fault of
	// the log; moving one is.
	applyAll(t, v, []eventlog.Event{outcomeOf(acme, "agent:build-bot", "often-0", Succeeded, at), measured(acme, "builder-1", "often-0", 5, true, at),
		changeClaimed(acme, "agent:build-bot", "often-0", Change{}, 0, at)})
	if err := v.Apply(moveEvent("often-0", Granted, at)); err == nil {
		t.Error("a forgotten lease was granted")
	}
}

// Of steps that each run once, no more are kept than keptMost; a lease whose
// key is not revoked yet is kept whatever its age.
func TestViewKeepsNoMoreThanItsMost(t *testing.T) {
	v := NewView()
	applyAll(t, v, []eventlog.Event{requested(buildBot(), "keyed", testStep(), Amounts{}, "", t0), granted(acme, "keyed", decision{account: "vault"}, t0, t0),
		started(acme, "agent:build-bot", "keyed", t0), keyIssued(acme, "keyed", Key{ID: "k1"}, t0), released(acme, "agent:build-bot", "keyed", ReasonReleased, Amounts{}, t0)})
	for i := range keptMost + 2*keptSlack {
		applyRun(t, v, "l"+strconv.Itoa(i), "make "+strconv.Itoa(i), t0.Add(time.Duration(i+1)*time.Second))
	}
	if got := len(v.Leases()); got > keptMost+keptSlack {
		t.Errorf("the view holds %d leases, over its most", got)
	}
	if got := v.Unrevoked(); len(got) != 1 || got[0].ID != "keyed" {
		t.Errorf("the lease whose key is still to be revoked: %+v", got)
	}
}

// Leases released with no word of how their run went take no place of those
// of the same step that were measured.
func TestViewKeepsAStepsMeasuredRuns(t *testing.T) {
	v := NewView()
	at := t0
	for i := range keptPerStep {
		at = at.Add(time.Second)
		id := "measured-" + strconv.Itoa(i)
		applyAll(t, v, append(path(id, Running), measured(acme, "builder-1", id, 5, true, at), moveEvent(id, Released, at)))
	}
	for i := range 3 * (keptLatest + keptSlack) {
		at = at.Add(time.Second)
		applyRun(t, v, "l"+strconv.Itoa(i), testStep().Command, at)
	}
	kept, rest := 0, 0
	for _, l := range v.Leases() {
		if l.Peak != nil {
			kept++
		} else {
			rest++
		}
	}
	if kept != keptPerStep || rest > keptLatest+keptPerStep+keptSlack {
		t.Errorf("the view holds %d measured runs, want all %d, and %d others", kept, keptPerStep, rest)
	}
}

// A view that keeps all, for a replay, forgets nothing.
func TestViewThatKeepsAll(t *testing.T) {
	v := NewView()
	v.keepAll = true
	const n = keptLatest + 2*keptSlack
	for i := range n {
		applyRun(t, v, "l"+strconv.Itoa(i), "make test", t0.Add(time.Duration(i)*time.Second))
	}
	if got := len(v.Leases()); got != n || v.Forgotten() != 0 {
		t.Errorf("held %d, forgot %d", got, v.Forgotten())
	}
}
