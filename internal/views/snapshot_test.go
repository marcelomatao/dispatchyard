package views_test

import (
	"errors"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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
