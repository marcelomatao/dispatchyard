package views_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

func applied(r *views.Runner[*kvView]) int {
	var n int
	r.Read(func(v *kvView, _ eventlog.Anchor) { n = v.applied })
	return n
}

func getSnapshot(t *testing.T, snaps views.SnapshotStore, c eventlog.CustomerID) views.Snapshot {
	t.Helper()
	snap, err := snaps.Get(t.Context(), c)
	if err != nil {
		t.Fatalf("get snapshot of %s: %v", c, err)
	}
	return snap
}

// fixedSnapshots hands back one snapshot for any customer, as a damaged or
// misfiled snapshot store might.
type fixedSnapshots struct{ snap views.Snapshot }

func (f fixedSnapshots) Put(context.Context, views.Snapshot) error { return nil }

func (f fixedSnapshots) Get(context.Context, eventlog.CustomerID) (views.Snapshot, error) {
	return f.snap, nil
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

func TestRestartFromASnapshotGivesTheStateBefore(t *testing.T) {
	s, snaps := memory.New(), views.NewMemorySnapshots()
	rng := rand.New(rand.NewPCG(21, 22))
	events := randomEvents(rng, eventlog.Anchor{}, 50)
	head := appendAll(t, s, eventlog.Anchor{}, events)

	before := views.New(s, acme, newKV, views.WithSnapshots(snaps, 0), views.WithPageSize(8))
	stop := startRun(t, before)
	waitApplied(t, before, head.Seq)
	if err := before.TakeSnapshot(t.Context()); err != nil {
		t.Fatalf("take snapshot: %v", err)
	}
	if got := getSnapshot(t, snaps, acme); got.Anchor != head || got.Customer != acme {
		t.Fatalf("snapshot taken at %+v for %s, want %+v", got.Anchor, got.Customer, head)
	}
	more := randomEvents(rng, head, 7)
	head = appendAll(t, s, head, more)
	waitApplied(t, before, head.Seq)
	wantState, wantAnchor := runnerState(t, before)
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}

	after := views.New(s, acme, newKV, views.WithSnapshots(snaps, 0))
	catchUp(t, after)
	if err := after.SnapshotSkipped(); err != nil {
		t.Fatalf("snapshot was not used: %v", err)
	}
	if got, anchor := runnerState(t, after); got != wantState || anchor != wantAnchor {
		t.Fatalf("after restart:\n got %s at seq %d\nwant %s at seq %d", got, anchor.Seq, wantState, wantAnchor.Seq)
	}
	if n := applied(after); n != len(more) {
		t.Fatalf("restart applied %d events, want only the %d after the snapshot", n, len(more))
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

func TestASnapshotThatDoesNotMatchTheLogIsIgnored(t *testing.T) {
	events := randomEvents(rand.New(rand.NewPCG(25, 26)), eventlog.Anchor{}, 30)
	s := memory.New()
	appendAll(t, s, eventlog.Anchor{}, events)

	// A good snapshot at seq 20, to spoil in each case.
	snaps := views.NewMemorySnapshots()
	src := memory.New()
	appendAll(t, src, eventlog.Anchor{}, events[:20])
	catchUp(t, views.New(src, acme, newKV, views.WithSnapshots(snaps, 20)))
	good := getSnapshot(t, snaps, acme)
	if good.Anchor != events[19].Anchor() {
		t.Fatalf("setup: snapshot at seq %d, want 20", good.Anchor.Seq)
	}

	cases := map[string]struct {
		spoil  func(*views.Snapshot)
		format uint32
	}{
		"other hash":        {spoil: func(s *views.Snapshot) { s.Anchor.Hash[0] ^= 1 }},
		"past the log head": {spoil: func(s *views.Snapshot) { s.Anchor.Seq = 99 }},
		"other customer":    {spoil: func(s *views.Snapshot) { s.Customer = "globex" }},
		"other format":      {spoil: func(*views.Snapshot) {}, format: 2},
		"unreadable view":   {spoil: func(s *views.Snapshot) { s.View = []byte("{not json") }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			bad := good
			bad.View = append([]byte(nil), good.View...)
			tc.spoil(&bad)
			opts := []views.Option{views.WithSnapshots(fixedSnapshots{snap: bad}, 0)}
			if tc.format != 0 {
				opts = append(opts, views.WithSnapshotFormat(tc.format))
			}
			r := views.New(s, acme, newKV, opts...)
			catchUp(t, r)
			if err := r.SnapshotSkipped(); !errors.Is(err, views.ErrSnapshotUnusable) {
				t.Fatalf("snapshot skipped: got %v, want ErrSnapshotUnusable", err)
			}
			if got, anchor := runnerState(t, r); got != replay(t, events) || anchor != events[29].Anchor() {
				t.Fatalf("state after ignoring the snapshot is %s at seq %d", got, anchor.Seq)
			}
			if n := applied(r); n != len(events) {
				t.Fatalf("applied %d events, want a full rebuild of %d", n, len(events))
			}
		})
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

// TestPropertySnapshotRestoreEqualsRebuild extends the plan's property to
// snapshots: while a runner follows random batches and takes snapshots every
// few events and on demand, the live state equals a full rebuild with no
// snapshot, and equals restoring the latest snapshot and catching up.
func TestPropertySnapshotRestoreEqualsRebuild(t *testing.T) {
	for seed := range uint64(60) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 77))
			s, snaps := memory.New(), views.NewMemorySnapshots()
			every := uint64(rng.IntN(20) + 1)
			live := views.New(s, acme, newKV, views.WithSnapshots(snaps, every),
				views.WithPageSize(rng.IntN(8)+1))
			stop := startRun(t, live)

			var events []eventlog.Event
			head := eventlog.Anchor{}
			for n := rng.IntN(150) + 1; len(events) < n; {
				batch := randomEvents(rng, head, min(rng.IntN(10)+1, n-len(events)))
				head = appendAll(t, s, head, batch)
				events = append(events, batch...)
				if rng.IntN(4) == 0 && live.Anchor().Seq > 0 {
					// On demand, while the runner may be applying or snapshotting.
					if err := live.TakeSnapshot(t.Context()); err != nil {
						t.Fatalf("take snapshot: %v", err)
					}
				}
			}
			waitApplied(t, live, head.Seq)
			liveState, _ := runnerState(t, live)
			if err := stop(); !errors.Is(err, context.Canceled) {
				t.Fatalf("live runner: %v", err)
			}

			rebuilt := views.New(s, acme, newKV)
			catchUp(t, rebuilt)
			restored := views.New(s, acme, newKV, views.WithSnapshots(snaps, 0))
			catchUp(t, restored)
			if err := restored.SnapshotSkipped(); err != nil {
				t.Fatalf("snapshot not used: %v", err)
			}
			want := replay(t, events)
			for name, r := range map[string]*views.Runner[*kvView]{"rebuilt": rebuilt, "restored": restored} {
				if got, anchor := runnerState(t, r); got != want || anchor != head {
					t.Fatalf("%s state at seq %d:\n got %s\nwant %s (live %s)", name, anchor.Seq, got, want, liveState)
				}
			}
			if liveState != want {
				t.Fatalf("live state:\n got %s\nwant %s", liveState, want)
			}
			snap, err := snaps.Get(t.Context(), acme)
			if err == nil && applied(restored) != int(head.Seq-snap.Anchor.Seq) {
				t.Fatalf("restored runner applied %d events after a snapshot at seq %d of %d",
					applied(restored), snap.Anchor.Seq, head.Seq)
			}
		})
	}
}
