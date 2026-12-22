// Package storetest is the conformance suite every oidc.Store must pass.
// Each store's own tests call Run with a constructor for a fresh, empty
// store that reads the time from the clock it is given.
package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// Clock is a clock the suite moves by hand.
type Clock struct{ t time.Time }

// Now returns the clock's time.
func (c *Clock) Now() time.Time { return c.t }

// Advance moves the clock on by d.
func (c *Clock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// Run runs the whole suite against stores made by newStore. Each subtest
// gets its own store and clock.
func Run(t *testing.T, newStore func(t *testing.T, now func() time.Time) oidc.Store) {
	tests := map[string]func(*testing.T, *Clock, oidc.Store){
		"PutAndRead":      testPutAndRead,
		"PutReplaces":     testPutReplaces,
		"ExpiredIsGone":   testExpiredIsGone,
		"Touch":           testTouch,
		"TouchNeedsALive": testTouchNeedsALive,
		"Delete":          testDelete,
		"KeysAreSeparate": testKeysAreSeparate,
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			c := &Clock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
			test(t, c, newStore(t, c.Now))
		})
	}
}

// Key returns a store key as the oidc package makes them: 64 hex digits.
func Key(b byte) string {
	k := make([]byte, 64)
	for i := range k {
		k[i] = "0123456789abcdef"[(int(b)+i)%16]
	}
	return string(k)
}

// Session returns a session with every field set, ending in an hour.
func Session(c *Clock, subject string) oidc.Session {
	now := c.Now()
	return oidc.Session{
		Subject: subject, Issuer: "https://id.example.test", Email: subject + "@example.test",
		EmailVerified: true, Groups: []string{"ops", "dev"},
		AuthTime: now.Add(-time.Minute), Created: now, LastSeen: now,
		ExpiresAt: now.Add(time.Hour), FormToken: "form-" + subject,
	}
}

func wantSession(t *testing.T, s oidc.Store, key string, want oidc.Session) {
	t.Helper()
	got, err := s.Session(t.Context(), key)
	if err != nil {
		t.Fatalf("Session(%s) error = %v", key[:8], err)
	}
	if !same(got, want) {
		t.Errorf("Session(%s) = %+v, want %+v", key[:8], got, want)
	}
}

func wantGone(t *testing.T, s oidc.Store, key string) {
	t.Helper()
	if _, err := s.Session(t.Context(), key); !errors.Is(err, oidc.ErrNotFound) {
		t.Errorf("Session(%s) error = %v, want ErrNotFound", key[:8], err)
	}
}

// same compares sessions with times by instant, since a store may keep
// another location or a coarser precision than nanoseconds.
func same(a, b oidc.Session) bool {
	for _, p := range [][2]*time.Time{{&a.AuthTime, &b.AuthTime}, {&a.Created, &b.Created},
		{&a.LastSeen, &b.LastSeen}, {&a.ExpiresAt, &b.ExpiresAt}} {
		if !p[0].Truncate(time.Microsecond).Equal(p[1].Truncate(time.Microsecond)) {
			return false
		}
		*p[0], *p[1] = time.Time{}, time.Time{}
	}
	if len(a.Groups) == 0 && len(b.Groups) == 0 {
		a.Groups, b.Groups = nil, nil
	}
	return reflect.DeepEqual(a, b)
}

func put(t *testing.T, s oidc.Store, key string, sess oidc.Session) {
	t.Helper()
	if err := s.PutSession(t.Context(), key, sess); err != nil {
		t.Fatalf("PutSession(%s) error = %v", key[:8], err)
	}
}

func testPutAndRead(t *testing.T, c *Clock, s oidc.Store) {
	wantGone(t, s, Key(1))
	want := Session(c, "ada")
	put(t, s, Key(1), want)
	wantSession(t, s, Key(1), want)

	none := Session(c, "bob")
	none.Email, none.EmailVerified, none.Groups = "", false, nil
	put(t, s, Key(2), none)
	wantSession(t, s, Key(2), none)
}

func testPutReplaces(t *testing.T, c *Clock, s oidc.Store) {
	put(t, s, Key(1), Session(c, "ada"))
	want := Session(c, "bob")
	put(t, s, Key(1), want)
	wantSession(t, s, Key(1), want)
}

func testExpiredIsGone(t *testing.T, c *Clock, s oidc.Store) {
	want := Session(c, "ada")
	put(t, s, Key(1), want)
	c.Advance(time.Hour - time.Second)
	wantSession(t, s, Key(1), want)
	c.Advance(time.Second)
	wantGone(t, s, Key(1))
}

func testTouch(t *testing.T, c *Clock, s oidc.Store) {
	want := Session(c, "ada")
	put(t, s, Key(1), want)
	c.Advance(30 * time.Minute)
	want.LastSeen, want.ExpiresAt = c.Now(), c.Now().Add(time.Hour)
	if err := s.TouchSession(t.Context(), Key(1), want.LastSeen, want.ExpiresAt); err != nil {
		t.Fatalf("TouchSession error = %v", err)
	}
	wantSession(t, s, Key(1), want)
	c.Advance(time.Hour - time.Second)
	wantSession(t, s, Key(1), want)
}

// A request that ends after a sign-out, or after the session expired,
// cannot bring the session back.
func testTouchNeedsALive(t *testing.T, c *Clock, s oidc.Store) {
	ctx := t.Context()
	if err := s.TouchSession(ctx, Key(1), c.Now(), c.Now().Add(time.Hour)); !errors.Is(err, oidc.ErrNotFound) {
		t.Errorf("TouchSession(none) error = %v, want ErrNotFound", err)
	}
	put(t, s, Key(2), Session(c, "ada"))
	c.Advance(time.Hour)
	if err := s.TouchSession(ctx, Key(2), c.Now(), c.Now().Add(time.Hour)); !errors.Is(err, oidc.ErrNotFound) {
		t.Errorf("TouchSession(expired) error = %v, want ErrNotFound", err)
	}
	wantGone(t, s, Key(2))
}

func testDelete(t *testing.T, c *Clock, s oidc.Store) {
	ctx := t.Context()
	put(t, s, Key(1), Session(c, "ada"))
	if err := s.DeleteSession(ctx, Key(1)); err != nil {
		t.Fatalf("DeleteSession error = %v", err)
	}
	wantGone(t, s, Key(1))
	if err := s.TouchSession(ctx, Key(1), c.Now(), c.Now().Add(time.Hour)); !errors.Is(err, oidc.ErrNotFound) {
		t.Errorf("TouchSession(deleted) error = %v, want ErrNotFound", err)
	}
	if err := s.DeleteSession(ctx, Key(1)); err != nil {
		t.Errorf("deleting a deleted session: %v, want nil", err)
	}
}

func testKeysAreSeparate(t *testing.T, c *Clock, s oidc.Store) {
	ada, bob := Session(c, "ada"), Session(c, "bob")
	put(t, s, Key(1), ada)
	put(t, s, Key(2), bob)
	if err := s.DeleteSession(t.Context(), Key(1)); err != nil {
		t.Fatal(err)
	}
	wantGone(t, s, Key(1))
	wantSession(t, s, Key(2), bob)
}
