package views_test

import (
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

func getSnapshot(t *testing.T, snaps views.SnapshotStore, c eventlog.CustomerID) views.Snapshot {
	t.Helper()
	snap, err := snaps.Get(t.Context(), c)
	if err != nil {
		t.Fatalf("get snapshot of %s: %v", c, err)
	}
	return snap
}

func catchUp(t *testing.T, r *views.Runner[*kvView]) {
	t.Helper()
	if err := r.CatchUp(t.Context()); err != nil {
		t.Fatalf("catch up: %v", err)
	}
}

func TestMemorySnapshotsKeepTheLatestPerCustomer(t *testing.T) {
	ctx := t.Context()
	snaps := views.NewMemorySnapshots()
	if _, err := snaps.Get(ctx, acme); !errors.Is(err, views.ErrNoSnapshot) {
		t.Fatalf("get with none stored: got %v, want ErrNoSnapshot", err)
	}
	first := views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 3, Hash: eventlog.Hash{3}},
		Format: 1, View: []byte("three")}
	second := views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 9, Hash: eventlog.Hash{9}},
		Format: 1, View: []byte("nine")}
	other := views.Snapshot{Customer: "globex", Anchor: eventlog.Anchor{Seq: 1}, Format: 1, View: []byte("g")}
	for _, s := range []views.Snapshot{first, second, other} {
		if err := snaps.Put(ctx, s); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	second.View[0] = 'X' // the store kept its own copy
	got := getSnapshot(t, snaps, acme)
	if got.Anchor.Seq != 9 || string(got.View) != "nine" || got.Customer != acme || got.Format != 1 {
		t.Fatalf("latest snapshot of acme: got %+v", got)
	}
	got.View[0] = 'Y' // and hands out copies
	if again := getSnapshot(t, snaps, acme); string(again.View) != "nine" {
		t.Fatalf("snapshot changed through a returned slice: %q", again.View)
	}
	if g := getSnapshot(t, snaps, "globex"); string(g.View) != "g" {
		t.Fatalf("snapshot of globex: got %+v", g)
	}
}

func TestSnapshotsAreTakenEveryNEvents(t *testing.T) {
	s, snaps := memory.New(), views.NewMemorySnapshots()
	events := randomEvents(rand.New(rand.NewPCG(23, 24)), eventlog.Anchor{}, 35)
	appendAll(t, s, eventlog.Anchor{}, events)
	r := views.New(s, acme, newKV, views.WithSnapshots(snaps, 10), views.WithPageSize(1))
	catchUp(t, r)
	if got, want := getSnapshot(t, snaps, acme).Anchor, events[29].Anchor(); got != want {
		t.Fatalf("latest automatic snapshot at seq %d, want %d", got.Seq, want.Seq)
	}
	// On demand, a snapshot is taken at once.
	if err := r.TakeSnapshot(t.Context()); err != nil {
		t.Fatalf("take snapshot: %v", err)
	}
	if got := getSnapshot(t, snaps, acme).Anchor; got != events[34].Anchor() {
		t.Fatalf("snapshot on demand at seq %d, want 35", got.Seq)
	}
}

func TestTakeSnapshotRefusesAViewItCannotTrust(t *testing.T) {
	good := memory.New()
	appendAll(t, good, eventlog.Anchor{}, seal(eventlog.Anchor{}, []eventlog.Event{event(typeSet, "a", "1")}))
	snaps := views.NewMemorySnapshots()

	noStore := views.New(good, acme, newKV)
	catchUp(t, noStore)
	if err := noStore.TakeSnapshot(t.Context()); err == nil {
		t.Error("snapshot with no snapshot store succeeded")
	}
	notStarted := views.New(good, acme, newKV, views.WithSnapshots(snaps, 0))
	if err := notStarted.TakeSnapshot(t.Context()); err == nil {
		t.Error("snapshot before the view was built succeeded")
	}
	// Here the snapshot would be taken after the refused event, so the view
	// may be part way through it.
	s := memory.New()
	appendAll(t, s, eventlog.Anchor{}, seal(eventlog.Anchor{}, []eventlog.Event{
		event(typeSet, "a", "1"), event(typeBoom, "b", ""),
	}))
	r := views.New(s, acme, newKV, views.WithSnapshots(snaps, 0))
	if err := r.CatchUp(t.Context()); err == nil {
		t.Fatal("catch up over a refused event succeeded")
	}
	if err := r.TakeSnapshot(t.Context()); err == nil {
		t.Error("snapshot after a refused event succeeded")
	}
	if _, err := snaps.Get(t.Context(), acme); !errors.Is(err, views.ErrNoSnapshot) {
		t.Fatalf("a refused snapshot was stored: %v", err)
	}
}
