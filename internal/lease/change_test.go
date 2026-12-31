package lease

import (
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func count(n uint64) *uint64 { return &n }

// A change claimed at release is recorded as the agent's own, in an event
// of its own; a count the agent left out stays unknown, never zero, and a
// release with no counts records no claim.
func TestReleaseRecordsTheClaimedChange(t *testing.T) {
	svc, _, store, h, l := running(t)
	claim := Change{Commits: count(3), LinesAdded: count(120), Files: count(4)}
	got, err := svc.Release(t.Context(), h, l.ID, Amounts{}, claim)
	if err != nil {
		t.Fatal(err)
	}
	if got.Change == nil || *got.Change.Commits != 3 || *got.Change.LinesAdded != 120 || got.Change.LinesRemoved != nil ||
		*got.Change.Files != 4 {
		t.Errorf("the recorded change is %+v, want the claim with lines removed unknown", got.Change)
	}
	head, err := store.Head(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	events, err := store.Read(t.Context(), acme, head.Seq, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("read the last event: %v, %v", events, err)
	}
	if e := events[0]; e.Type != TypeChangeClaimed || e.Actor != "agent:build-bot" || strings.Contains(string(e.Data), "lines_removed") {
		t.Errorf("the last event is %s by %s (%s), want the agent's claim without lines removed", e.Type, e.Actor, e.Data)
	}

	other, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Release(t.Context(), h, other.ID, Amounts{}, Change{}); err != nil || got.Change != nil {
		t.Errorf("a release with no counts: %+v, %v; want no change recorded", got.Change, err)
	}
}

// A claim for a lease not yet released, or a second one, is the log
// disagreeing with itself.
func TestViewRefusesOddClaims(t *testing.T) {
	v := NewView()
	applyAll(t, v, path("lse_1", Running))
	claim := changeClaimed(acme, "agent:build-bot", "lse_1", Change{Commits: count(1)}, 0, t0.Add(time.Minute))
	if err := v.Apply(claim); err == nil {
		t.Error("the view took a claim for a running lease")
	}
	applyAll(t, v, []eventlog.Event{moveEvent("lse_1", Released, t0.Add(time.Minute)), claim})
	if err := v.Apply(claim); err == nil {
		t.Error("the view took a second claim")
	}
}
