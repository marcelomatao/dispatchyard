// Package eventlog is Dispatchyard's append-only, hash-chained event log: the
// event envelope, its canonical encoding, the hash chain and the storage
// interface the log needs. Every other piece of state is a view built from it.
package eventlog

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// Hash is a SHA-256 hash in the chain.
type Hash [32]byte

// CustomerID names the customer an event belongs to. Every event has one, and
// each customer has its own sequence and its own chain.
type CustomerID string

// Event is one entry in the log: the CloudEvents fields, then Dispatchyard's
// own. The protobuf envelope in api/ carries the same fields on the wire.
type Event struct {
	// CloudEvents fields.
	ID              string
	Source          string
	Type            string
	Subject         string
	Time            time.Time
	DataContentType string
	Data            []byte

	// Customer the event belongs to.
	Customer CustomerID
	// Actor is who caused the event: a person, an agent or the broker itself.
	Actor string
	// Seq is the event's place in its customer's log, counting from 1.
	Seq uint64
	// PrevHash is the Hash of the event before it, or zero for Seq 1.
	PrevHash Hash
	// Hash covers every other field; see Chain.
	Hash Hash
	// SchemaVersion is the version of the Data schema for this Type.
	SchemaVersion uint32
}

// Size limits for one event. They keep a single event small enough to log,
// store and send without special handling.
const (
	MaxFieldSize = 1 << 10   // each text field
	MaxDataSize  = 256 << 10 // the Data payload
)

// ErrInvalid is returned for an event that may not go in the log.
var ErrInvalid = errors.New("eventlog: invalid event")

// Validate checks the fields an event needs before it is sealed and stored:
// the identifying fields are set, every text field is UTF-8 (the protobuf
// envelope requires it) and every field is within its size limit.
// The chain fields (Seq, PrevHash, Hash) are the log's to set and not checked.
func (e Event) Validate() error {
	required := []struct{ name, v string }{
		{"id", e.ID}, {"source", e.Source}, {"type", e.Type},
		{"customer", string(e.Customer)}, {"actor", e.Actor},
	}
	for _, f := range required {
		if f.v == "" {
			return fmt.Errorf("%w: %s is empty", ErrInvalid, f.name)
		}
	}
	for _, f := range append(required, struct{ name, v string }{"subject", e.Subject},
		struct{ name, v string }{"data content type", e.DataContentType}) {
		if len(f.v) > MaxFieldSize {
			return fmt.Errorf("%w: %s is %d bytes, over %d", ErrInvalid, f.name, len(f.v), MaxFieldSize)
		}
		if !utf8.ValidString(f.v) {
			return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalid, f.name)
		}
	}
	if len(e.Data) > MaxDataSize {
		return fmt.Errorf("%w: data is %d bytes, over %d", ErrInvalid, len(e.Data), MaxDataSize)
	}
	if e.Time.IsZero() {
		return fmt.Errorf("%w: time is not set", ErrInvalid)
	}
	if e.SchemaVersion == 0 {
		return fmt.Errorf("%w: schema version is 0", ErrInvalid)
	}
	return nil
}

// ErrMalformed is returned for bytes or an envelope that do not decode to an
// event: a damaged canonical encoding, or a protobuf envelope with bad hashes.
var ErrMalformed = errors.New("eventlog: malformed event encoding")

// canonicalMagic starts every canonical encoding and names its version.
const canonicalMagic = "DYE1"

// MarshalCanonical returns the event's canonical bytes: a fixed field order,
// fixed-width numbers and 4-byte lengths, so the same event always gives the
// same bytes and no two events give the same bytes. The hash chain is computed
// over these bytes, never over the wire format.
func (e Event) MarshalCanonical() []byte {
	b := make([]byte, 0, 160+len(e.Data))
	b = append(b, canonicalMagic...)
	for _, s := range []string{e.ID, e.Source, e.Type, e.Subject} {
		b = appendBytes(b, []byte(s))
	}
	b = binary.BigEndian.AppendUint64(b, uint64(e.Time.Unix()))       //nolint:gosec // two's complement, decoded back as int64
	b = binary.BigEndian.AppendUint32(b, uint32(e.Time.Nanosecond())) //nolint:gosec // always below 1e9
	b = appendBytes(b, []byte(e.DataContentType))
	b = appendBytes(b, e.Data)
	b = appendBytes(b, []byte(e.Customer))
	b = appendBytes(b, []byte(e.Actor))
	b = binary.BigEndian.AppendUint64(b, e.Seq)
	b = append(b, e.PrevHash[:]...)
	b = append(b, e.Hash[:]...)
	return binary.BigEndian.AppendUint32(b, e.SchemaVersion)
}

func appendBytes(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v))) //nolint:gosec // Validate keeps every field far below 4 GiB
	return append(b, v...)
}

// UnmarshalCanonical decodes bytes made by MarshalCanonical. It accepts only
// the exact canonical form, so decoding and encoding again gives the same bytes.
func UnmarshalCanonical(b []byte) (Event, error) {
	d := decoder{b: b}
	if string(d.next(len(canonicalMagic))) != canonicalMagic {
		return Event{}, fmt.Errorf("%w: not a %s encoding", ErrMalformed, canonicalMagic)
	}
	var e Event
	e.ID, e.Source, e.Type, e.Subject = d.str(), d.str(), d.str(), d.str()
	sec, nsec := int64(d.u64()), d.u32() //nolint:gosec // two's complement, as encoded
	if nsec >= 1e9 {
		d.fail("nanoseconds out of range")
	}
	e.Time = time.Unix(sec, int64(nsec)).UTC()
	e.DataContentType = d.str()
	if data := d.bytes(); len(data) > 0 {
		e.Data = append([]byte(nil), data...)
	}
	e.Customer, e.Actor = CustomerID(d.str()), d.str()
	e.Seq = d.u64()
	copy(e.PrevHash[:], d.next(len(e.PrevHash)))
	copy(e.Hash[:], d.next(len(e.Hash)))
	e.SchemaVersion = d.u32()
	if d.err == nil && len(d.b) != 0 {
		d.fail(fmt.Sprintf("%d bytes after the event", len(d.b)))
	}
	if d.err != nil {
		return Event{}, d.err
	}
	return e, nil
}

// decoder reads canonical fields and remembers the first error.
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
	if n < 0 || n > len(d.b) {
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

func (d *decoder) str() string { return string(d.bytes()) }
