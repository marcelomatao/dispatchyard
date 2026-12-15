package views_test

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

func newDir(t *testing.T, dir string) *views.DirSnapshots {
	t.Helper()
	d, err := views.NewDirSnapshots(dir)
	if err != nil {
		t.Fatalf("open snapshot dir %s: %v", dir, err)
	}
	return d
}

func put(t *testing.T, s views.SnapshotStore, snap views.Snapshot) {
	t.Helper()
	if err := s.Put(t.Context(), snap); err != nil {
		t.Fatalf("put snapshot of %s at seq %d: %v", snap.Customer, snap.Anchor.Seq, err)
	}
}

func sameSnapshot(a, b views.Snapshot) bool {
	return a.Customer == b.Customer && a.Anchor == b.Anchor && a.Format == b.Format && bytes.Equal(a.View, b.View)
}

// snapshotFiles returns the files in dir that are not temp files.
func snapshotFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !strings.Contains(e.Name(), ".tmp") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files
}

func TestDirSnapshotsRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshots") // made by NewDirSnapshots
	d := newDir(t, dir)
	if _, err := d.Get(t.Context(), acme); !errors.Is(err, views.ErrNoSnapshot) {
		t.Fatalf("get with none stored: got %v, want ErrNoSnapshot", err)
	}
	snaps := []views.Snapshot{
		{Customer: acme, Anchor: eventlog.Anchor{Seq: 3, Hash: eventlog.Hash{3, 1}}, Format: 1, View: []byte("old")},
		{Customer: "globex", Anchor: eventlog.Anchor{Seq: 1, Hash: eventlog.Hash{1}}, Format: 7, View: nil},
		{Customer: acme, Anchor: eventlog.Anchor{Seq: 9, Hash: eventlog.Hash{9, 9}}, Format: 2, View: []byte(`{"n":9}`)},
		{Customer: "../escape/..", Anchor: eventlog.Anchor{Seq: 2, Hash: eventlog.Hash{2}}, Format: 1, View: []byte("x")},
	}
	for _, s := range snaps {
		put(t, d, s)
	}
	// A new store on the same directory, as after a restart, reads them back.
	reopened := newDir(t, dir)
	for _, want := range snaps[1:] {
		got, err := reopened.Get(t.Context(), want.Customer)
		if err != nil || !sameSnapshot(got, want) {
			t.Fatalf("get %q: got %+v, %v; want %+v", want.Customer, got, err, want)
		}
	}
	// One file per customer, every one inside the directory.
	if files := snapshotFiles(t, dir); len(files) != 3 {
		t.Fatalf("snapshot dir holds %v, want one file for each of 3 customers", files)
	}
	if entries, err := os.ReadDir(filepath.Dir(dir)); err != nil || len(entries) != 1 {
		t.Fatalf("a snapshot was written outside its directory: %v, %v", entries, err)
	}
}

func TestDirSnapshotsWritesPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshots")
	d := newDir(t, dir)
	put(t, d, views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 1}, Format: 1, View: []byte("v")})
	put(t, d, views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 2}, Format: 1, View: []byte("w")})
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("snapshot dir holds %d entries after two puts, want 1 and no temp file", len(entries))
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("snapshot file mode %o, want 600", perm)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot dir: %v, %v; want mode 700", info, err)
	}
}

func TestDirSnapshotsSurviveAPartialTempFile(t *testing.T) {
	dir := t.TempDir()
	d := newDir(t, dir)
	good := views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 4, Hash: eventlog.Hash{4}}, Format: 1,
		View: []byte("good")}
	put(t, d, good)
	files := snapshotFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("snapshot dir holds %v, want 1 file", files)
	}
	// A crash in the middle of the next Put leaves part of a temp file.
	whole, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read snapshot file: %v", err)
	}
	stray := filepath.Join(dir, "."+filepath.Base(files[0])+".tmp-12345")
	if err := os.WriteFile(stray, whole[:len(whole)/2], 0o600); err != nil {
		t.Fatalf("write stray temp file: %v", err)
	}
	reopened := newDir(t, dir)
	if got, err := reopened.Get(t.Context(), acme); err != nil || !sameSnapshot(got, good) {
		t.Fatalf("get beside a partial temp file: got %+v, %v; want %+v", got, err, good)
	}
	newer := good
	newer.Anchor.Seq, newer.View = 5, []byte("newer")
	put(t, reopened, newer)
	if got, err := reopened.Get(t.Context(), acme); err != nil || !sameSnapshot(got, newer) {
		t.Fatalf("get after a put beside a partial temp file: got %+v, %v", got, err)
	}
}

func TestDirSnapshotsRefuseADamagedFile(t *testing.T) {
	dir := t.TempDir()
	d := newDir(t, dir)
	put(t, d, views.Snapshot{Customer: acme, Anchor: eventlog.Anchor{Seq: 4}, Format: 1, View: []byte("good")})
	file := snapshotFiles(t, dir)[0]
	whole, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read snapshot file: %v", err)
	}
	flipped := bytes.Clone(whole)
	flipped[len(flipped)/2] ^= 1
	// A file filed under acme's name that holds globex's snapshot.
	other := filepath.Join(t.TempDir(), "other")
	put(t, newDir(t, other), views.Snapshot{Customer: "globex", Anchor: eventlog.Anchor{Seq: 4}, Format: 1})
	misfiled, err := os.ReadFile(snapshotFiles(t, other)[0])
	if err != nil {
		t.Fatalf("read globex's snapshot file: %v", err)
	}
	for name, contents := range map[string][]byte{
		"truncated":   whole[:len(whole)-1],
		"flipped bit": flipped,
		"empty":       nil,
		"too long":    append(bytes.Clone(whole), 0),
		"misfiled":    misfiled,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(file, contents, 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			if _, err := d.Get(t.Context(), acme); !errors.Is(err, views.ErrCorruptSnapshot) {
				t.Fatalf("get a %s file: got %v, want ErrCorruptSnapshot", name, err)
			}
		})
	}
}

func TestRestartFromADirSnapshot(t *testing.T) {
	dir := t.TempDir()
	s := memory.New()
	rng := rand.New(rand.NewPCG(31, 32))
	before := views.New(s, acme, newKV, views.WithSnapshots(newDir(t, dir), 10))
	stop := startRun(t, before)
	var events []eventlog.Event
	head := eventlog.Anchor{}
	for range 6 {
		batch := randomEvents(rng, head, 7)
		head = appendAll(t, s, head, batch)
		events = append(events, batch...)
	}
	waitApplied(t, before, head.Seq)
	wantState, wantAnchor := runnerState(t, before)
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}

	after := views.New(s, acme, newKV, views.WithSnapshots(newDir(t, dir), 10))
	catchUp(t, after)
	if err := after.SnapshotSkipped(); err != nil {
		t.Fatalf("snapshot not used: %v", err)
	}
	if got, anchor := runnerState(t, after); got != wantState || anchor != wantAnchor || got != replay(t, events) {
		t.Fatalf("after restart:\n got %s at seq %d\nwant %s at seq %d", got, anchor.Seq, wantState, wantAnchor.Seq)
	}
	if n := applied(after); n >= len(events) {
		t.Fatalf("restart applied %d of %d events, want fewer from the snapshot", n, len(events))
	}

	// A damaged snapshot file means a full rebuild, with the reason kept.
	for _, f := range snapshotFiles(t, dir) {
		if err := os.WriteFile(f, []byte("DYS1 torn"), 0o600); err != nil {
			t.Fatalf("damage snapshot file: %v", err)
		}
	}
	rebuilt := views.New(s, acme, newKV, views.WithSnapshots(newDir(t, dir), 10))
	catchUp(t, rebuilt)
	if err := rebuilt.SnapshotSkipped(); !errors.Is(err, views.ErrSnapshotUnusable) ||
		!errors.Is(err, views.ErrCorruptSnapshot) {
		t.Fatalf("damaged snapshot skipped: got %v, want ErrSnapshotUnusable and ErrCorruptSnapshot", err)
	}
	if got, _ := runnerState(t, rebuilt); got != wantState || applied(rebuilt) != len(events) {
		t.Fatalf("rebuild after a damaged snapshot: %s after %d events", got, applied(rebuilt))
	}
}
