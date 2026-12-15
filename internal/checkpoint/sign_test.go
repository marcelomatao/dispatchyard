package checkpoint

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func newTestSigner(t *testing.T, id string) *Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSigner(id, priv)
	if err != nil {
		t.Fatalf("new signer %q: %v", id, err)
	}
	return s
}

func newTestVerifier(t *testing.T, signers ...*Signer) *Verifier {
	t.Helper()
	keys := make(map[string]ed25519.PublicKey, len(signers))
	for _, s := range signers {
		keys[s.KeyID()] = s.PublicKey()
	}
	v, err := NewVerifier(keys)
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}
	return v
}

func mustSign(t *testing.T, s *Signer, c eventlog.CustomerID, a eventlog.Anchor, at time.Time) Checkpoint {
	t.Helper()
	cp, err := s.Sign(c, a, at)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return cp
}

func TestSignedCheckpointVerifies(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	v := newTestVerifier(t, s)
	cp := mustSign(t, s, acme, testAnchor(7), testTime)
	if cp.Customer != acme || cp.Anchor != testAnchor(7) || !cp.Time.Equal(testTime) {
		t.Errorf("checkpoint fields = %+v, want customer, anchor and time as given", cp)
	}
	if cp.KeyID != "broker-1" {
		t.Errorf("key id = %q, want broker-1", cp.KeyID)
	}
	if len(cp.Signature) != ed25519.SignatureSize {
		t.Errorf("signature is %d bytes, want %d", len(cp.Signature), ed25519.SignatureSize)
	}
	if err := v.Verify(cp); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestChangedFieldBreaksTheSignature(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	other := newTestSigner(t, "broker-2")
	v := newTestVerifier(t, s, other)
	cases := []struct {
		name   string
		change func(*Checkpoint)
	}{
		{"customer", func(c *Checkpoint) { c.Customer = "c-other" }},
		{"seq", func(c *Checkpoint) { c.Anchor.Seq++ }},
		{"hash", func(c *Checkpoint) { c.Anchor.Hash[31] ^= 1 }},
		{"time seconds", func(c *Checkpoint) { c.Time = c.Time.Add(time.Second) }},
		{"time nanoseconds", func(c *Checkpoint) { c.Time = c.Time.Add(time.Nanosecond) }},
		{"key id of another trusted key", func(c *Checkpoint) { c.KeyID = "broker-2" }},
		{"signature", func(c *Checkpoint) { c.Signature[0] ^= 1 }},
		{"short signature", func(c *Checkpoint) { c.Signature = c.Signature[:10] }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := mustSign(t, s, acme, testAnchor(7), testTime)
			cp.Signature = bytes.Clone(cp.Signature)
			tc.change(&cp)
			err := v.Verify(cp)
			if !errors.Is(err, ErrBadSignature) {
				t.Fatalf("verify: err = %v, want ErrBadSignature", err)
			}
			var ce *Error
			if !errors.As(err, &ce) || ce.Seq != cp.Anchor.Seq {
				t.Errorf("verify: err = %#v, want an *Error naming seq %d", err, cp.Anchor.Seq)
			}
		})
	}
}

func TestUnknownKeyIsRefused(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	stranger := newTestSigner(t, "broker-9")
	v := newTestVerifier(t, s)
	cp := mustSign(t, stranger, acme, testAnchor(3), testTime)
	err := v.Verify(cp)
	if !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("verify: err = %v, want ErrUnknownKey", err)
	}
	if !strings.Contains(err.Error(), "seq 3") || !strings.Contains(err.Error(), "broker-9") {
		t.Errorf("error %q does not name the seq and the key", err)
	}
}

func TestForgedCheckpointUnderATrustedKeyIDIsRefused(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	forger := newTestSigner(t, "broker-1") // same id, another key
	v := newTestVerifier(t, s)
	cp := mustSign(t, forger, acme, testAnchor(3), testTime)
	if err := v.Verify(cp); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("verify: err = %v, want ErrBadSignature", err)
	}
}

func TestSignRefusesBadInput(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	cases := []struct {
		name     string
		customer eventlog.CustomerID
		anchor   eventlog.Anchor
		at       time.Time
	}{
		{"empty customer", "", testAnchor(1), testTime},
		{"long customer", eventlog.CustomerID(strings.Repeat("c", eventlog.MaxFieldSize+1)), testAnchor(1), testTime},
		{"seq 0", acme, eventlog.Anchor{}, testTime},
		{"zero time", acme, testAnchor(1), time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Sign(tc.customer, tc.anchor, tc.at); !errors.Is(err, ErrInvalid) {
				t.Errorf("sign: err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewSignerRefusesBadInput(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		id   string
		key  ed25519.PrivateKey
	}{
		{"empty id", "", priv},
		{"id with a slash", "a/b", priv},
		{"id starting with a dot", ".hidden", priv},
		{"long id", strings.Repeat("k", MaxKeyIDSize+1), priv},
		{"short key", "broker-1", priv[:10]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewSigner(tc.id, tc.key); !errors.Is(err, ErrInvalid) {
				t.Errorf("new signer: err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewVerifierRefusesBadKeys(t *testing.T) {
	if _, err := NewVerifier(map[string]ed25519.PublicKey{"k": make([]byte, 5)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("short public key: err = %v, want ErrInvalid", err)
	}
	if _, err := NewVerifier(map[string]ed25519.PublicKey{"": make([]byte, ed25519.PublicKeySize)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty key id: err = %v, want ErrInvalid", err)
	}
}

func TestVerifierKeepsItsOwnCopyOfTheKeys(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	pub := bytes.Clone(s.PublicKey())
	keys := map[string]ed25519.PublicKey{"broker-1": pub}
	v, err := NewVerifier(keys)
	if err != nil {
		t.Fatal(err)
	}
	pub[0] ^= 1
	keys["broker-1"] = newTestSigner(t, "x").PublicKey()
	if err := v.Verify(mustSign(t, s, acme, testAnchor(1), testTime)); err != nil {
		t.Fatalf("verify after the caller changed its map: %v", err)
	}
}

func TestSignerDoesNotPrintItsKey(t *testing.T) {
	s := newTestSigner(t, "broker-1")
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(format, s)
		if strings.Contains(out, fmt.Sprintf("%x", s.key.Seed()[:8])) || strings.Contains(out, fmt.Sprintf("%v", []byte(s.key[:8]))) {
			t.Errorf("%s prints key bytes: %s", format, out)
		}
	}
}
