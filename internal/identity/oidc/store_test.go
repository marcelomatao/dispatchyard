package oidc

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// fakeClock is a clock tests move by hand.
type fakeClock struct{ t time.Time }

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func TestMemoryStoreSessions(t *testing.T) {
	clock := newFakeClock()
	st := NewMemoryStore(clock.Now)
	ctx := t.Context()
	want := Session{
		Subject: "sub-1", Issuer: "https://id.example.test", Email: "a@example.test",
		Groups: []string{"ops"}, AuthTime: clock.Now(), Created: clock.Now(),
		LastSeen: clock.Now(), ExpiresAt: clock.Now().Add(time.Hour),
	}
	if err := st.PutSession(ctx, "k1", want); err != nil {
		t.Fatal(err)
	}
	want.Groups[0] = "changed by the caller"
	got, err := st.Session(ctx, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Groups, []string{"ops"}) {
		t.Errorf("the store kept the caller's slice: groups = %v", got.Groups)
	}
	got.Groups[0] = "changed by a reader"
	if again, _ := st.Session(ctx, "k1"); again.Groups[0] != "ops" {
		t.Errorf("the store handed out its own slice: groups = %v", again.Groups)
	}
	if _, err := st.Session(ctx, "other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Session(unknown) error = %v, want ErrNotFound", err)
	}

	clock.Advance(time.Hour)
	if _, err := st.Session(ctx, "k1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Session(expired) error = %v, want ErrNotFound", err)
	}

	if err := st.PutSession(ctx, "k2", Session{ExpiresAt: clock.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, "k2"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Session(ctx, "k2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Session(deleted) error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSession(ctx, "k2"); err != nil {
		t.Errorf("deleting a deleted session: %v, want nil", err)
	}
}

func TestMemoryStoreLoginsAreTakenOnce(t *testing.T) {
	clock := newFakeClock()
	st := NewMemoryStore(clock.Now)
	ctx := t.Context()
	want := Login{State: "s", Nonce: "n", Verifier: "v", ReturnTo: "/board",
		MaxAge: time.Minute, ExpiresAt: clock.Now().Add(10 * time.Minute)}
	if err := st.PutLogin(ctx, "k", want); err != nil {
		t.Fatal(err)
	}
	got, err := st.TakeLogin(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("TakeLogin() = %+v, want %+v", got, want)
	}
	if _, err := st.TakeLogin(ctx, "k"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second TakeLogin() error = %v, want ErrNotFound", err)
	}

	if err := st.PutLogin(ctx, "late", want); err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Minute)
	if _, err := st.TakeLogin(ctx, "late"); !errors.Is(err, ErrNotFound) {
		t.Errorf("TakeLogin(expired) error = %v, want ErrNotFound", err)
	}
}

// TestMemoryStoreIsBounded checks that anyone opening /auth/login over and
// over cannot grow the store without end: past the cap, expired entries are
// swept, and if none are, the store refuses.
func TestMemoryStoreIsBounded(t *testing.T) {
	clock := newFakeClock()
	st := NewMemoryStore(clock.Now)
	st.maxEntries = 3
	ctx := t.Context()
	soon := Login{ExpiresAt: clock.Now().Add(time.Minute)}
	later := Login{ExpiresAt: clock.Now().Add(time.Hour)}
	for _, k := range []string{"a", "b"} {
		if err := st.PutLogin(ctx, k, soon); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutLogin(ctx, "c", later); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLogin(ctx, "d", later); !errors.Is(err, ErrFull) {
		t.Fatalf("PutLogin() past the cap error = %v, want ErrFull", err)
	}
	clock.Advance(time.Minute)
	if err := st.PutLogin(ctx, "d", later); err != nil {
		t.Fatalf("PutLogin() after the expired entries went: %v", err)
	}

	sess := Session{ExpiresAt: clock.Now().Add(time.Hour)}
	for _, k := range []string{"s1", "s2", "s3"} {
		if err := st.PutSession(ctx, k, sess); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutSession(ctx, "s4", sess); !errors.Is(err, ErrFull) {
		t.Fatalf("PutSession() past the cap error = %v, want ErrFull", err)
	}
	// Replacing a session that is already there never needs room.
	if err := st.PutSession(ctx, "s1", sess); err != nil {
		t.Fatalf("PutSession() over an existing key: %v", err)
	}
}

func TestMemoryStoreTouchNeverBringsASessionBack(t *testing.T) {
	clock := newFakeClock()
	st := NewMemoryStore(clock.Now)
	ctx := t.Context()
	if err := st.PutSession(ctx, "k", Session{ExpiresAt: clock.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	later := clock.Now().Add(time.Minute)
	if err := st.TouchSession(ctx, "k", later, later.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Session(ctx, "k")
	if err != nil || !got.LastSeen.Equal(later) || !got.ExpiresAt.Equal(later.Add(time.Hour)) {
		t.Errorf("after a touch: %+v, %v", got, err)
	}
	if err := st.DeleteSession(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchSession(ctx, "k", later, later.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("TouchSession(deleted) error = %v, want ErrNotFound", err)
	}
	if _, err := st.Session(ctx, "k"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the touch brought the deleted session back: %v", err)
	}
	if err := st.PutSession(ctx, "old", Session{ExpiresAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if err := st.TouchSession(ctx, "old", clock.Now(), clock.Now().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("TouchSession(expired) error = %v, want ErrNotFound", err)
	}
}
