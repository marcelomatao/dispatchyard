package sealing

import (
	"context"
	"errors"
	"testing"
)

func TestMemoryKeyStore(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryKeyStore()
	if _, err := s.Get(ctx, "c-alice"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("get missing: err = %v, want ErrNoKey", err)
	}
	in := []byte("wrapped")
	if err := s.Put(ctx, "c-alice", in); err != nil {
		t.Fatal(err)
	}
	in[0] = 'X'
	got, err := s.Get(ctx, "c-alice")
	if err != nil || string(got) != "wrapped" {
		t.Fatalf("get = %q, %v; the store kept the caller's slice", got, err)
	}
	got[0] = 'Y'
	if again, _ := s.Get(ctx, "c-alice"); string(again) != "wrapped" {
		t.Fatalf("get = %q; the store handed out its own slice", again)
	}
	if err := s.Put(ctx, "c-alice", []byte("other")); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second put: err = %v, want ErrKeyExists", err)
	}
}
