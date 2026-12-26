package sealing

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func TestDestroyedKeyMakesOldFieldsUnreadable(t *testing.T) {
	k, _ := newTestKeyring(t)
	ctx := context.Background()
	aliceField := mustEncrypt(t, k, alice, "alice's secret", "ev-1/f")
	bobField := mustEncrypt(t, k, bob, "bob's secret", "ev-1/f")

	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatalf("destroy: %v", err)
	}
	if _, err := k.Decrypt(ctx, alice, "r", aliceField, []byte("ev-1/f")); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("decrypt after destroy: err = %v, want ErrKeyDestroyed", err)
	}
	if got, err := k.Decrypt(ctx, bob, "r", bobField, []byte("ev-1/f")); err != nil || string(got) != "bob's secret" {
		t.Errorf("another customer's field after destroy: %q, %v", got, err)
	}
}

func TestDestroyedCustomerIsNotReKeyed(t *testing.T) {
	k, store := newTestKeyring(t)
	ctx := context.Background()
	mustEncrypt(t, k, alice, "secret", "f")
	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Encrypt(ctx, alice, "r", []byte("new"), []byte("f")); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("encrypt after destroy: err = %v, want ErrKeyDestroyed", err)
	}
	if _, err := store.Get(ctx, alice); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("store get after destroy: err = %v, want ErrKeyDestroyed", err)
	}
	if err := store.Put(ctx, alice, []byte("a new wrapped key")); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("store put after destroy: err = %v, want ErrKeyDestroyed", err)
	}
}

func TestDestroyKeyForACustomerWithNoKeyBlocksTheirFirstKey(t *testing.T) {
	k, _ := newTestKeyring(t)
	ctx := context.Background()
	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatalf("destroy a customer with no key: %v", err)
	}
	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatalf("destroy twice: %v", err)
	}
	if _, err := k.Encrypt(ctx, alice, "r", []byte("x"), nil); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("encrypt: err = %v, want ErrKeyDestroyed", err)
	}
}

func TestDestroyKeyRefusesAnEmptyCustomer(t *testing.T) {
	k, _ := newTestKeyring(t)
	if err := k.DestroyKey(context.Background(), ""); !errors.Is(err, ErrNoCustomer) {
		t.Fatalf("err = %v, want ErrNoCustomer", err)
	}
}

func TestMemoryKeyStoreDropsTheKeyBytesOnDestroy(t *testing.T) {
	s := NewMemoryKeyStore()
	ctx := context.Background()
	if err := s.Put(ctx, alice, []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	if err := s.Destroy(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if left := s.keys[alice]; len(left) != 0 {
		t.Fatalf("the store still holds %d bytes of the destroyed key", len(left))
	}
}

// TestDestroyedKeyLeavesTheChainWhole is the task's done check: fields sealed
// into events stay in the log, the destruction is logged as an event, the
// chain still verifies, and the fields no longer open.
func TestDestroyedKeyLeavesTheChainWhole(t *testing.T) {
	k, _ := newTestKeyring(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	event := func(i int, typ string, data []byte) eventlog.Event {
		return eventlog.Event{
			ID: fmt.Sprintf("ev-%d", i), Source: "/broker", Type: typ, Time: at,
			DataContentType: "application/octet-stream", Data: data,
			Customer: alice, Actor: "broker", SchemaVersion: 1,
		}
	}

	var chain []eventlog.Event
	var prev eventlog.Anchor
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("ev-%d", i)
		e := event(i, "dev.dispatchyard.test.prompt", mustEncrypt(t, k, alice, "prompt "+id, id+"/data"))
		e = e.Seal(prev)
		chain, prev = append(chain, e), e.Anchor()
	}

	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatal(err)
	}
	logged := event(4, KeyDestroyedType, nil).Seal(prev)
	if err := logged.Validate(); err != nil {
		t.Fatalf("key destroyed event: %v", err)
	}
	chain = append(chain, logged)

	if err := eventlog.VerifyChain(eventlog.Anchor{}, chain); err != nil {
		t.Fatalf("chain after destroying the key: %v", err)
	}
	for _, e := range chain[:3] {
		if _, err := k.Decrypt(ctx, alice, "r", e.Data, []byte(e.ID+"/data")); !errors.Is(err, ErrKeyDestroyed) {
			t.Errorf("%s: err = %v, want ErrKeyDestroyed", e.ID, err)
		}
	}
}
