// Package checkpoint signs the head of a customer's event log now and then, and
// checks the log against those signatures. The hash chain alone catches any
// change before the last event; a signed checkpoint also catches a changed and
// resealed last event, and events dropped from the end, back to the latest
// checkpoint.
package checkpoint

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Checkpoint is a signed statement that a customer's log had the given anchor
// at the given time.
type Checkpoint struct {
	Customer eventlog.CustomerID
	// Anchor is the seq and the chain hash of the event the checkpoint covers.
	Anchor eventlog.Anchor
	// Time is when the checkpoint was taken, by the caller's clock.
	Time time.Time
	// KeyID names the key that signed it.
	KeyID string
	// Signature is the Ed25519 signature over the checkpoint's signed bytes.
	Signature []byte
}

// ErrMalformed is returned for bytes that are not a checkpoint encoding.
var ErrMalformed = errors.New("checkpoint: malformed encoding")

// domain starts every encoding: it keeps a checkpoint signature from being
// valid as any other kind of signed message, and names the version.
const domain = "dispatchyard checkpoint v1"

// signedBytes is the canonical encoding the signature covers: the domain,
// then each field in a fixed order, numbers big-endian, strings length-prefixed.
func (c Checkpoint) signedBytes() []byte {
	b := make([]byte, 0, len(domain)+64+len(c.Customer)+len(c.KeyID))
	b = append(b, domain...)
	b = appendBytes(b, []byte(c.Customer))
	b = binary.BigEndian.AppendUint64(b, c.Anchor.Seq)
	b = append(b, c.Anchor.Hash[:]...)
	b = binary.BigEndian.AppendUint64(b, uint64(c.Time.Unix()))       //nolint:gosec // two's complement, decoded back as int64
	b = binary.BigEndian.AppendUint32(b, uint32(c.Time.Nanosecond())) //nolint:gosec // always below 1e9
	return appendBytes(b, []byte(c.KeyID))
}

// MarshalBinary returns the checkpoint as stored: its signed bytes followed by
// the length-prefixed signature.
func (c Checkpoint) MarshalBinary() []byte {
	return appendBytes(c.signedBytes(), c.Signature)
}

// UnmarshalCheckpoint decodes bytes made by MarshalBinary. It accepts only the
// exact encoding; it does not check the signature (a Verifier does).
func UnmarshalCheckpoint(b []byte) (Checkpoint, error) {
	d := decoder{b: b}
	if string(d.next(len(domain))) != domain {
		return Checkpoint{}, fmt.Errorf("%w: does not start with %q", ErrMalformed, domain)
	}
	var c Checkpoint
	c.Customer = eventlog.CustomerID(d.bytes())
	c.Anchor.Seq = d.u64()
	copy(c.Anchor.Hash[:], d.next(len(c.Anchor.Hash)))
	sec, nsec := int64(d.u64()), d.u32() //nolint:gosec // two's complement, as encoded
	if nsec >= 1e9 {
		d.fail("nanoseconds out of range")
	}
	c.Time = time.Unix(sec, int64(nsec)).UTC()
	c.KeyID = string(d.bytes())
	c.Signature = append([]byte(nil), d.bytes()...)
	if d.err == nil && len(d.b) != 0 {
		d.fail(fmt.Sprintf("%d bytes after the checkpoint", len(d.b)))
	}
	if d.err != nil {
		return Checkpoint{}, d.err
	}
	return c, nil
}

func appendBytes(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v))) //nolint:gosec // validate keeps every field far below 4 GiB
	return append(b, v...)
}

// decoder reads the encoding and remembers the first error.
type decoder struct {
	b   []byte
	err error
}

func (d *decoder) fail(why string) {
	if d.err == nil {
		d.err = fmt.Errorf("%w: %s", ErrMalformed, why)
	}
}

func (d *decoder) next(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n > len(d.b) {
		d.fail("truncated")
		return nil
	}
	v := d.b[:n]
	d.b = d.b[n:]
	return v
}

func (d *decoder) u32() uint32 {
	if v := d.next(4); v != nil {
		return binary.BigEndian.Uint32(v)
	}
	return 0
}

func (d *decoder) u64() uint64 {
	if v := d.next(8); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

func (d *decoder) bytes() []byte {
	n := d.u32()
	if uint64(n) > uint64(len(d.b)) {
		d.fail("truncated")
		return nil
	}
	return d.next(int(n))
}
