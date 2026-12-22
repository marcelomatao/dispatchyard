package oidc

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func testLogin(now time.Time) Login {
	return Login{
		State: newID(), Nonce: newID(), Verifier: newID(),
		ReturnTo: "/board/blockers?level=C", MaxAge: 5 * time.Minute,
		ExpiresAt: now.Add(loginTimeout),
	}
}

func testSealer(t *testing.T) *loginSealer {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s, err := newLoginSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLoginCookieRoundTrip(t *testing.T) {
	clock := newFakeClock()
	s := testSealer(t)
	want := testLogin(clock.Now())
	v, err := s.seal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{want.State, want.Nonce, want.Verifier, "board"} {
		if strings.Contains(v, secret) {
			t.Errorf("the cookie shows %q in the clear", secret)
		}
	}
	got, err := s.open(v, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.State != want.State || got.Nonce != want.Nonce || got.Verifier != want.Verifier ||
		got.ReturnTo != want.ReturnTo || got.MaxAge != want.MaxAge || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("opened %+v, want %+v", got, want)
	}
	again, err := s.seal(want)
	if err != nil {
		t.Fatal(err)
	}
	if again == v {
		t.Error("sealing the same sign-in twice gave the same cookie")
	}
}

// TestLoginCookieRefused checks that only an unchanged cookie sealed under
// the broker's key, and not yet expired, opens.
func TestLoginCookieRefused(t *testing.T) {
	clock := newFakeClock()
	s := testSealer(t)
	v, err := s.seal(testLogin(clock.Now()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		t.Fatal(err)
	}
	flipped := append([]byte(nil), raw...)
	flipped[len(flipped)/2] ^= 1
	version := append([]byte(nil), raw...)
	version[0]++
	other, err := testSealer(t).seal(testLogin(clock.Now()))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"empty":           "",
		"not base64":      "not*base64",
		"too short":       base64.RawURLEncoding.EncodeToString(raw[:20]),
		"a changed bit":   base64.RawURLEncoding.EncodeToString(flipped),
		"another version": base64.RawURLEncoding.EncodeToString(version),
		"another key":     other,
		"too long":        strings.Repeat("A", maxLoginCookie+1),
	}
	for name, c := range cases {
		if _, err := s.open(c, clock.Now()); !errors.Is(err, errLoginCookie) {
			t.Errorf("%s: open = %v, want errLoginCookie", name, err)
		}
	}
	clock.Advance(loginTimeout)
	if _, err := s.open(v, clock.Now()); !errors.Is(err, errLoginCookie) {
		t.Errorf("expired: open = %v, want errLoginCookie", err)
	}
}

// TestLoginCookieFitsTheLongestReturn checks that a sign-in with the
// longest page to return to still fits in one cookie.
func TestLoginCookieFitsTheLongestReturn(t *testing.T) {
	clock := newFakeClock()
	s := testSealer(t)
	l := testLogin(clock.Now())
	l.ReturnTo = "/" + strings.Repeat("a", maxReturn-1)
	v, err := s.seal(l)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) > maxLoginCookie {
		t.Errorf("the cookie is %d bytes, over the %d it may have", len(v), maxLoginCookie)
	}
	if _, err := s.open(v, clock.Now()); err != nil {
		t.Errorf("open: %v", err)
	}
}

func TestNewLoginSealerWantsA32ByteKey(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := newLoginSealer(make([]byte, n)); err == nil {
			t.Errorf("a %d-byte key was taken", n)
		}
	}
}
