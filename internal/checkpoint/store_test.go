package checkpoint

import (
	"bytes"
	"errors"
	"testing"
)

// testStoreConformance runs the behaviour every Store must have.
func testStoreConformance(t *testing.T, newStore func(t *testing.T) Store) {
	t.Run("empty", func(t *testing.T) {
		s := newStore(t)
		list, err := s.List(t.Context(), acme)
		if err != nil || len(list) != 0 {
			t.Errorf("list = %v, %v; want none", list, err)
		}
		if _, ok, err := s.Latest(t.Context(), acme); ok || err != nil {
			t.Errorf("latest: ok = %v, err = %v; want no checkpoint", ok, err)
		}
	})

	t.Run("lists in seq order and returns the latest", func(t *testing.T) {
		s := newStore(t)
		seqs := []uint64{1, 2, 9, 10, 99, 100, 1000}
		for _, seq := range seqs {
			if err := s.Append(t.Context(), rawCheckpoint(seq)); err != nil {
				t.Fatalf("append seq %d: %v", seq, err)
			}
		}
		list, err := s.List(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != len(seqs) {
			t.Fatalf("listed %d checkpoints, want %d", len(list), len(seqs))
		}
		for i, cp := range list {
			want := rawCheckpoint(seqs[i])
			if cp.Customer != want.Customer || cp.Anchor != want.Anchor || !cp.Time.Equal(want.Time) ||
				cp.KeyID != want.KeyID || !bytes.Equal(cp.Signature, want.Signature) {
				t.Errorf("checkpoint %d = %+v, want %+v", i, cp, want)
			}
		}
		latest, ok, err := s.Latest(t.Context(), acme)
		if err != nil || !ok || latest.Anchor.Seq != 1000 {
			t.Errorf("latest = seq %d, %v, %v; want seq 1000", latest.Anchor.Seq, ok, err)
		}
	})

	t.Run("refuses a checkpoint not after the latest", func(t *testing.T) {
		s := newStore(t)
		if err := s.Append(t.Context(), rawCheckpoint(5)); err != nil {
			t.Fatal(err)
		}
		for _, seq := range []uint64{5, 4} {
			if err := s.Append(t.Context(), rawCheckpoint(seq)); !errors.Is(err, ErrStale) {
				t.Errorf("append seq %d after 5: err = %v, want ErrStale", seq, err)
			}
		}
	})

	t.Run("refuses an invalid checkpoint", func(t *testing.T) {
		s := newStore(t)
		cp := rawCheckpoint(1)
		cp.Customer = ""
		if err := s.Append(t.Context(), cp); !errors.Is(err, ErrInvalid) {
			t.Errorf("append with no customer: err = %v, want ErrInvalid", err)
		}
	})

	t.Run("keeps customers apart", func(t *testing.T) {
		s := newStore(t)
		other := rawCheckpoint(3)
		other.Customer = "c-other"
		for _, cp := range []Checkpoint{rawCheckpoint(7), other} {
			if err := s.Append(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
		}
		list, err := s.List(t.Context(), "c-other")
		if err != nil || len(list) != 1 || list[0].Customer != "c-other" || list[0].Anchor.Seq != 3 {
			t.Errorf("list for c-other = %+v, %v; want its one checkpoint", list, err)
		}
	})

	t.Run("does not share signature bytes with the caller", func(t *testing.T) {
		s := newStore(t)
		cp := rawCheckpoint(1)
		cp.Signature = bytes.Clone(cp.Signature)
		if err := s.Append(t.Context(), cp); err != nil {
			t.Fatal(err)
		}
		cp.Signature[0] ^= 1
		list, err := s.List(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		list[0].Signature[1] ^= 1
		again, _, err := s.Latest(t.Context(), acme)
		if err != nil || !bytes.Equal(again.Signature, rawCheckpoint(1).Signature) {
			t.Errorf("stored signature changed through a caller's slice: %x, %v", again.Signature, err)
		}
	})
}

func TestMemoryStore(t *testing.T) {
	testStoreConformance(t, func(*testing.T) Store { return NewMemoryStore() })
}
