package checkpoint

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const acme eventlog.CustomerID = "c-acme"

// testTime is a fixed instant with nanoseconds, so the encoding is exercised.
var testTime = time.Date(2026, 12, 15, 10, 30, 0, 123456789, time.UTC)

func testAnchor(seq uint64) eventlog.Anchor {
	a := eventlog.Anchor{Seq: seq}
	for i := range a.Hash {
		a.Hash[i] = byte(seq) + byte(i)
	}
	return a
}

// rawCheckpoint is a checkpoint with a made-up signature, for encoding tests.
func rawCheckpoint(seq uint64) Checkpoint {
	return Checkpoint{
		Customer: acme, Anchor: testAnchor(seq), Time: testTime, KeyID: "broker-1",
		Signature: bytes.Repeat([]byte{0xab}, 64),
	}
}

func TestEncodingRoundTrips(t *testing.T) {
	cp := rawCheckpoint(42)
	b := cp.MarshalBinary()
	got, err := UnmarshalCheckpoint(b)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Customer != cp.Customer || got.Anchor != cp.Anchor || !got.Time.Equal(cp.Time) ||
		got.KeyID != cp.KeyID || !bytes.Equal(got.Signature, cp.Signature) {
		t.Errorf("round trip gave %+v, want %+v", got, cp)
	}
	if !bytes.Equal(got.MarshalBinary(), b) {
		t.Error("encoding the decoded checkpoint gives other bytes")
	}
}

func TestEncodingStartsWithTheDomainAndVersion(t *testing.T) {
	cp := rawCheckpoint(1)
	if !bytes.HasPrefix(cp.signedBytes(), []byte("dispatchyard checkpoint v1")) {
		t.Errorf("signed bytes start %q, want the domain prefix", cp.signedBytes()[:30])
	}
}

func TestSignedBytesDifferWhenAnyFieldDiffers(t *testing.T) {
	base := rawCheckpoint(7)
	cases := []struct {
		name   string
		change func(*Checkpoint)
	}{
		{"customer", func(c *Checkpoint) { c.Customer = "c-other" }},
		{"seq", func(c *Checkpoint) { c.Anchor.Seq++ }},
		{"hash", func(c *Checkpoint) { c.Anchor.Hash[31] ^= 1 }},
		{"time seconds", func(c *Checkpoint) { c.Time = c.Time.Add(time.Second) }},
		{"time nanoseconds", func(c *Checkpoint) { c.Time = c.Time.Add(time.Nanosecond) }},
		{"key id", func(c *Checkpoint) { c.KeyID = "broker-2" }},
		// Moving a byte between two length-prefixed fields must not give the same bytes.
		{"byte moved from customer to key id", func(c *Checkpoint) { c.Customer, c.KeyID = "c-acm", "ebroker-1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.change(&changed)
			if bytes.Equal(changed.signedBytes(), base.signedBytes()) {
				t.Error("signed bytes did not change")
			}
		})
	}
	// The signature itself is not signed.
	other := base
	other.Signature = []byte{1}
	if !bytes.Equal(other.signedBytes(), base.signedBytes()) {
		t.Error("signed bytes depend on the signature")
	}
}

func TestUnmarshalRejectsDamage(t *testing.T) {
	b := rawCheckpoint(9).MarshalBinary()
	cases := map[string][]byte{
		"empty":           nil,
		"wrong prefix":    append([]byte("dispatchyard checkpoint v2"), b[len("dispatchyard checkpoint v1"):]...),
		"truncated":       b[:len(b)-1],
		"trailing byte":   append(bytes.Clone(b), 0),
		"huge length":     append([]byte("dispatchyard checkpoint v1"), 0xff, 0xff, 0xff, 0xff),
		"only the prefix": []byte("dispatchyard checkpoint v1"),
	}
	for name, damaged := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := UnmarshalCheckpoint(damaged); !errors.Is(err, ErrMalformed) {
				t.Errorf("unmarshal: err = %v, want ErrMalformed", err)
			}
		})
	}
}
