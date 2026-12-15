package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// listStore is a checkpoint Store that returns whatever list the test gives it.
type listStore []Checkpoint

func (s listStore) Append(context.Context, Checkpoint) error { return errors.New("read only") }

func (s listStore) List(context.Context, eventlog.CustomerID) ([]Checkpoint, error) {
	return s, nil
}

func (s listStore) Latest(context.Context, eventlog.CustomerID) (Checkpoint, bool, error) {
	if len(s) == 0 {
		return Checkpoint{}, false, nil
	}
	return s[len(s)-1], true, nil
}

// wantCheckpointError checks that err wraps kind and names seq.
func wantCheckpointError(t *testing.T, err, kind error, seq uint64) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("verify: err = %v, want %v", err, kind)
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Seq != seq || ce.Customer != acme {
		t.Fatalf("verify: err = %#v, want an *Error naming seq %d of %s", err, seq, acme)
	}
}

// signedLog returns n sealed events and a checkpoint store with a checkpoint
// at each of seqs, all signed by s.
func signedLog(t *testing.T, s *Signer, n int, seqs ...uint64) ([]eventlog.Event, *MemoryStore) {
	t.Helper()
	events := sealedEvents(acme, eventlog.Anchor{}, n)
	store := NewMemoryStore()
	for _, seq := range seqs {
		if err := store.Append(t.Context(), mustSign(t, s, acme, events[seq-1].Anchor(), testTime)); err != nil {
			t.Fatal(err)
		}
	}
	return events, store
}

func TestVerifyAcceptsALogAndItsCheckpoints(t *testing.T) {
	log := memory.New()
	store := newTestFolderStore(t, t.TempDir())
	s := newTestSigner(t, "broker-1")
	v := newTestVerifier(t, s)
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, store, s, Policy{Every: 400, Interval: time.Hour}, clk)

	if err := Verify(t.Context(), log, store, v, acme); err != nil {
		t.Fatalf("empty log, no checkpoints: %v", err)
	}
	// More than two read pages, with checkpoints on both sides of page edges.
	for _, n := range []int{1, 300, 450, 500, 7} {
		appendEvents(t, log, acme, n)
		clk.Advance(time.Hour)
		if _, ok, err := c.Tick(t.Context(), acme); err != nil || !ok {
			t.Fatalf("tick: ok = %v, err = %v", ok, err)
		}
	}
	appendEvents(t, log, acme, 3) // events past the latest checkpoint are fine
	if err := Verify(t.Context(), log, store, v, acme); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestVerifyCatchesAChangedAndResealedLastEvent(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	events, store := signedLog(t, s, 5, 2, 5)
	changed := events[4]
	changed.Data = []byte(`{"n":"rewritten"}`)
	changed = changed.Seal(events[3].Anchor())
	tampered := append(append([]eventlog.Event(nil), events[:4]...), changed)
	if err := eventlog.VerifyChain(eventlog.Anchor{}, tampered); err != nil {
		t.Fatalf("the hash chain alone should not catch this: %v", err)
	}
	err := Verify(t.Context(), &sliceLog{events: tampered}, store, newTestVerifier(t, s), acme)
	wantCheckpointError(t, err, ErrMismatch, 5)
}

func TestVerifyCatchesEventsDroppedFromTheEnd(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	for _, keep := range []int{4, 2, 0} {
		events, store := signedLog(t, s, 5, 2, 5)
		err := Verify(t.Context(), &sliceLog{events: events[:keep]}, store, newTestVerifier(t, s), acme)
		wantCheckpointError(t, err, ErrTruncated, 5)
	}
}

func TestVerifyFailsOnAForgedCheckpoint(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	v := newTestVerifier(t, s)
	t.Run("signed by another key under the trusted id", func(t *testing.T) {
		events, store := signedLog(t, s, 6, 3)
		forger := newTestSigner(t, "broker-1")
		if err := store.Append(t.Context(), mustSign(t, forger, acme, events[5].Anchor(), testTime)); err != nil {
			t.Fatal(err)
		}
		err := Verify(t.Context(), &sliceLog{events: events}, store, v, acme)
		wantCheckpointError(t, err, ErrBadSignature, 6)
	})
	t.Run("signed by an untrusted key", func(t *testing.T) {
		events, store := signedLog(t, newTestSigner(t, "broker-9"), 6, 6)
		err := Verify(t.Context(), &sliceLog{events: events}, store, v, acme)
		wantCheckpointError(t, err, ErrUnknownKey, 6)
	})
	t.Run("a field changed after signing", func(t *testing.T) {
		events, store := signedLog(t, s, 6, 4)
		list, err := store.List(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		list[0].Time = list[0].Time.Add(time.Second)
		err = Verify(t.Context(), &sliceLog{events: events}, listStore(list), v, acme)
		wantCheckpointError(t, err, ErrBadSignature, 4)
	})
}

func TestVerifyFailsWhenTheCheckpointFileIsDeleted(t *testing.T) {
	dir := t.TempDir()
	log, store := memory.New(), newTestFolderStore(t, dir)
	s := newTestSigner(t, "broker-1")
	c := newTestCheckpointer(t, log, store, s, Policy{Every: 10}, &fakeClock{now: testTime})
	appendEvents(t, log, acme, 4)
	if _, ok, err := c.Tick(t.Context(), acme); err != nil || !ok {
		t.Fatalf("tick: ok = %v, err = %v", ok, err)
	}
	v := newTestVerifier(t, s)
	if err := Verify(t.Context(), log, store, v, acme); err != nil {
		t.Fatalf("verify before the delete: %v", err)
	}
	files := checkpointFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("files = %v, want one", files)
	}
	if err := os.Remove(filepath.Join(dir, firstKey(files))); err != nil {
		t.Fatal(err)
	}
	wantCheckpointError(t, Verify(t.Context(), log, store, v, acme), ErrMissing, 4)
}

func TestVerifyFailsOnACheckpointThatDoesNotMatchTheLog(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	events := sealedEvents(acme, eventlog.Anchor{}, 5)
	wrong := events[2].Anchor()
	wrong.Hash[0] ^= 1
	store := listStore{mustSign(t, s, acme, wrong, testTime)}
	err := Verify(t.Context(), &sliceLog{events: events}, store, newTestVerifier(t, s), acme)
	wantCheckpointError(t, err, ErrMismatch, 3)
}

func TestVerifyRefusesCheckpointsOutOfOrder(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	events := sealedEvents(acme, eventlog.Anchor{}, 5)
	cp := func(seq uint64) Checkpoint { return mustSign(t, s, acme, events[seq-1].Anchor(), testTime) }
	for name, list := range map[string]listStore{
		"backwards": {cp(2), cp(4), cp(3)},
		"repeated":  {cp(2), cp(3), cp(3)},
	} {
		t.Run(name, func(t *testing.T) {
			err := Verify(t.Context(), &sliceLog{events: events}, list, newTestVerifier(t, s), acme)
			wantCheckpointError(t, err, ErrMismatch, 3)
		})
	}
}

func TestVerifyRefusesAnotherCustomersCheckpoint(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	events := sealedEvents(acme, eventlog.Anchor{}, 3)
	theirs := mustSign(t, s, "c-other", events[2].Anchor(), testTime)
	err := Verify(t.Context(), &sliceLog{events: events}, listStore{theirs}, newTestVerifier(t, s), acme)
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("verify: err = %v, want ErrMismatch", err)
	}
}

func TestVerifyFailsOnABrokenChain(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	events, store := signedLog(t, s, 5, 5)
	events[1].Actor = "intruder" // changed, not resealed
	err := Verify(t.Context(), &sliceLog{events: events}, store, newTestVerifier(t, s), acme)
	if !errors.Is(err, eventlog.ErrBrokenChain) {
		t.Fatalf("verify: err = %v, want eventlog.ErrBrokenChain", err)
	}
}
