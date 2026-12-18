package agent

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// fakeClock is a clock tests move by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)} }

// jwksOf returns the JSON Web Key Set holding the public halves of keys.
func jwksOf(t *testing.T, keys ...jose.JSONWebKey) string {
	t.Helper()
	set := jose.JSONWebKeySet{}
	for _, k := range keys {
		set.Keys = append(set.Keys, k.Public())
	}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ecKey(t *testing.T, kid string) jose.JSONWebKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return jose.JSONWebKey{Key: k, KeyID: kid, Algorithm: string(jose.ES256), Use: "sig"}
}

func edKey(t *testing.T, kid string) jose.JSONWebKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return jose.JSONWebKey{Key: k, KeyID: kid, Algorithm: string(jose.EdDSA), Use: "sig"}
}

func newTestKeys(as *fakeAS, clock *fakeClock, issuer string) *issuerKeys {
	return newIssuerKeys(issuer, newHTTPClient(&http.Client{Transport: as}), clock.Now)
}

func TestKeysRefusesBadKeySets(t *testing.T) {
	ec := ecKey(t, "k1")
	tests := []struct {
		name string
		jwks func(t *testing.T) (status int, body string)
	}{
		{"server error", func(*testing.T) (int, string) { return http.StatusInternalServerError, "" }},
		{"not JSON", func(*testing.T) (int, string) { return http.StatusOK, "{" }},
		{"too large", func(t *testing.T) (int, string) {
			return http.StatusOK, jwksOf(t, ec)[:10] + strings.Repeat(" ", maxDocBytes) + `"keys":[]}`
		}},
		{"a private key", func(t *testing.T) (int, string) {
			b, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{ec}})
			return http.StatusOK, string(b)
		}},
		{"a symmetric key", func(t *testing.T) (int, string) {
			b, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
				{Key: []byte("0123456789abcdef0123456789abcdef"), KeyID: "k1", Algorithm: "HS256"}}})
			return http.StatusOK, string(b)
		}},
		{"an encryption key", func(t *testing.T) (int, string) {
			k := ec.Public()
			k.Use = "enc"
			return http.StatusOK, jwksOf(t, k)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			as := newFakeAS()
			as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK,
				asMetadata(testIssuer, testIssuer+"/jwks"))
			status, body := tc.jwks(t)
			as.set(testIssuer+"/jwks", status, body)
			if _, err := newTestKeys(as, newClock(), testIssuer).key(t.Context(), "k1"); err == nil {
				t.Fatal("key() error = nil, want an error")
			}
		})
	}
}

func TestKeysSkipsKeysItCannotUse(t *testing.T) {
	as := newFakeAS()
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/jwks"))
	edk := edKey(t, "good")
	good := edk.Public()
	goodJSON, _ := json.Marshal(good)
	as.set(testIssuer+"/jwks", http.StatusOK,
		`{"keys":[{"kty":"unknown","kid":"odd"},{"kty":"oct","kid":"sym","k":"AAAA"},`+string(goodJSON)+`]}`)
	keys := newTestKeys(as, newClock(), testIssuer)
	if _, err := keys.key(t.Context(), "good"); err != nil {
		t.Fatalf("key(good) error = %v", err)
	}
	if _, err := keys.key(t.Context(), "sym"); !errors.Is(err, errUnknownKey) {
		t.Errorf("key(sym) error = %v, want errUnknownKey", err)
	}
}

func TestKeysRefetchesForANewKeyAtMostSoOften(t *testing.T) {
	k1, k2 := ecKey(t, "k1"), ecKey(t, "k2")
	as := newFakeAS()
	jwks := testIssuer + "/jwks"
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK, asMetadata(testIssuer, jwks))
	as.set(jwks, http.StatusOK, jwksOf(t, k1))
	clock := newClock()
	keys := newTestKeys(as, clock, testIssuer)

	if _, err := keys.key(t.Context(), "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.key(t.Context(), "k1"); err != nil {
		t.Fatal(err)
	}
	if n := as.count(jwks); n != 1 {
		t.Fatalf("key set fetched %d times for a known key, want 1", n)
	}

	// The server rotates to k2. A token signed with k2 soon after the last
	// fetch waits for the refresh interval: unknown key ids are not allowed
	// to make the broker fetch on every request.
	as.set(jwks, http.StatusOK, jwksOf(t, k2))
	if _, err := keys.key(t.Context(), "k2"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("key(k2) right after a fetch error = %v, want errUnknownKey", err)
	}
	if n := as.count(jwks); n != 1 {
		t.Fatalf("key set fetched %d times, want still 1", n)
	}
	clock.Add(minRefresh)
	if _, err := keys.key(t.Context(), "k2"); err != nil {
		t.Fatalf("key(k2) after the interval error = %v", err)
	}
	if _, err := keys.key(t.Context(), "nope"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("key(nope) error = %v, want errUnknownKey", err)
	}
	if n := as.count(jwks); n != 2 {
		t.Errorf("key set fetched %d times, want 2", n)
	}
	// k1 is gone from the set, so it is no longer accepted.
	clock.Add(minRefresh)
	if _, err := keys.key(t.Context(), "k1"); !errors.Is(err, errUnknownKey) {
		t.Errorf("key(k1) after rotation error = %v, want errUnknownKey", err)
	}
}

func TestKeysRefetchesAStaleSet(t *testing.T) {
	k1 := ecKey(t, "k1")
	as := newFakeAS()
	jwks := testIssuer + "/jwks"
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK, asMetadata(testIssuer, jwks))
	as.set(jwks, http.StatusOK, jwksOf(t, k1))
	clock := newClock()
	keys := newTestKeys(as, clock, testIssuer)
	if _, err := keys.key(t.Context(), "k1"); err != nil {
		t.Fatal(err)
	}
	clock.Add(maxKeyAge)
	// The server is down: the known key still works, from the cache.
	as.set(jwks, http.StatusServiceUnavailable, "")
	if _, err := keys.key(t.Context(), "k1"); err != nil {
		t.Fatalf("key(k1) with the server down error = %v", err)
	}
	if n := as.count(jwks); n != 2 {
		t.Errorf("key set fetched %d times, want 2 (a stale set is refreshed)", n)
	}
}

func TestKeysFetchesOnceForManyCallers(t *testing.T) {
	k1 := ecKey(t, "k1")
	as := newFakeAS()
	jwks := testIssuer + "/jwks"
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK, asMetadata(testIssuer, jwks))
	as.set(jwks, http.StatusOK, jwksOf(t, k1))
	keys := newTestKeys(as, newClock(), testIssuer)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := keys.key(t.Context(), "k1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := as.count(jwks); n != 1 {
		t.Errorf("key set fetched %d times by 20 callers, want 1", n)
	}
}
