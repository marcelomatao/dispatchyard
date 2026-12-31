package answer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// RecordedType is the CloudEvents type of the event that records a signed
// answer. Its Subject is the blocker's id and its Data is JSON, version 1.
// The blocker view reads it as blocker.AnsweredType.
const RecordedType = blocker.AnsweredType

// ReversedType is the CloudEvents type of the event that records a person's
// answer in place of the one a blocker had. It is a RecordedType event
// whose data also says, in reverses, what gave the answer it replaces. The
// blocker view reads it as blocker.ReversedType.
const ReversedType = blocker.ReversedType

// MaxReasonLen is the longest reason, in characters, the answer tool's limit.
const MaxReasonLen = 2000

const (
	recordedVersion = 1
	eventSource     = "/answer"
)

// ErrForbidden is returned by Open when the reader is not of the answer's
// customer.
var ErrForbidden = errors.New("answer: the reader is not of the answer's customer")

// Recorded is an answer read back from its event, with the reason given for
// it, masked; the reason is empty when none was given.
type Recorded struct {
	Answer Answer
	Reason string
}

// recordedData is the Data of a recorded event, version 1: the wire answer
// without its option and text, which are sealed with the reason.
type recordedData struct {
	BlockerID  string `json:"blocker_id"`
	Level      string `json:"level"`
	AnsweredBy string `json:"answered_by"`
	AnsweredAt string `json:"answered_at"`
	ExpiresAt  string `json:"expires_at"`
	Signature  string `json:"signature"`
	// Sealed is sealedAnswer as JSON, sealed with the customer's key.
	Sealed []byte `json:"sealed"`
	// Reverses is set on a ReversedType event.
	Reverses *Reversed `json:"reverses,omitempty"`
}

// Reversed is what gave the answer that a reversal replaces: the answerer's
// kind, and its subject, such as a rule's id and version.
type Reversed struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
}

// ReversedOf returns what gave the answer that the ReversedType event e
// replaces, or ErrMalformed for an event that is not one.
func ReversedOf(e eventlog.Event) (Reversed, error) {
	var d recordedData
	if e.Type != ReversedType || e.SchemaVersion != recordedVersion {
		return Reversed{}, malformedf("event type %q version %d", e.Type, e.SchemaVersion)
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || d.BlockerID != e.Subject || d.Reverses == nil {
		return Reversed{}, malformedf("the data does not decode or does not say what it reverses")
	}
	return *d.Reverses, nil
}

// GivenBy returns the blocker and the answerer of the answer that e, a
// RecordedType or ReversedType event, records, which are in clear.
func GivenBy(e eventlog.Event) (blockerID string, by Answerer, err error) {
	var d recordedData
	if e.Type != RecordedType && e.Type != ReversedType || e.SchemaVersion != recordedVersion {
		return "", Answerer{}, malformedf("event type %q version %d", e.Type, e.SchemaVersion)
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || d.BlockerID != e.Subject {
		return "", Answerer{}, malformedf("the data does not decode or names another blocker")
	}
	a := Answer{By: Answerer{Name: d.AnsweredBy}}
	if err := parseToken(d.Signature, &a); err != nil {
		return "", Answerer{}, err
	}
	return d.BlockerID, a.By, nil
}

// sealedAnswer is what may hold anything the answerer or the agent wrote.
type sealedAnswer struct {
	Option string `json:"option,omitempty"`
	Text   string `json:"text,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Record returns the event that records the signed answer a, with the
// reason given for it masked. The option, the text and the reason are sealed
// with the customer's key, bound to this answer's signature; the rest,
// signature token included, is in clear. The event is not yet in a chain:
// the caller seals it after its customer's head and appends it. Record does
// not check the signature; the caller records only what its Signer returned.
func Record(ctx context.Context, keys blocker.Sealer, a Answer, reason string) (eventlog.Event, error) {
	return record(ctx, keys, a, reason, nil)
}

// record is Record, or, with reverses, the event that puts a in place of the
// answer that reverses gave.
func record(ctx context.Context, keys blocker.Sealer, a Answer, reason string, reverses *Reversed) (eventlog.Event, error) {
	typ := RecordedType
	if reverses != nil {
		typ = ReversedType
	}
	reason = mask.Mask(reason)
	if reason != "" && !validText(reason, MaxReasonLen) {
		return eventlog.Event{}, invalidf("the reason is not UTF-8 or over %d characters", MaxReasonLen)
	}
	w := a.Wire()
	if _, err := ParseWire(w); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: the answer is not a signed answer: %w", ErrInvalid, err)
	}
	plain, err := json.Marshal(sealedAnswer{Option: a.Option, Text: a.Text, Reason: reason})
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("answer: encode: %w", err)
	}
	sealed, err := keys.Encrypt(ctx, a.Customer, a.BlockerID, plain, binding(typ, a))
	clear(plain)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("answer: seal: %w", err)
	}
	data, err := json.Marshal(recordedData{
		BlockerID: a.BlockerID, Level: w.Level, AnsweredBy: w.AnsweredBy,
		AnsweredAt: w.AnsweredAt, ExpiresAt: w.ExpiresAt, Signature: w.Signature, Sealed: sealed, Reverses: reverses,
	})
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("answer: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: a.BlockerID,
		Time: a.AnsweredAt, DataContentType: "application/json", Data: data,
		Customer: a.Customer, Actor: a.By.Kind.String() + ":" + a.By.Name, SchemaVersion: recordedVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return e, nil
}

// Open reads a recorded answer back from the event Record made, or the one
// that reversed another, for a reader
// of customer reader. It returns ErrForbidden for a reader of another
// customer, ErrMalformed for an event Record did not make, and the sealing
// package's errors, such as sealing.ErrKeyDestroyed, when the sealed part
// does not open. It does not check the signature: Verify does.
func Open(ctx context.Context, keys blocker.Opener, reader eventlog.CustomerID, e eventlog.Event) (Recorded, error) {
	if reader == "" || reader != e.Customer {
		return Recorded{}, ErrForbidden
	}
	if e.Type != RecordedType && e.Type != ReversedType || e.SchemaVersion != recordedVersion {
		return Recorded{}, malformedf("event type %q version %d", e.Type, e.SchemaVersion)
	}
	var d recordedData
	if err := json.Unmarshal(e.Data, &d); err != nil || d.BlockerID != e.Subject {
		return Recorded{}, malformedf("the data does not decode or names another blocker")
	}
	var signed Answer
	if err := parseToken(d.Signature, &signed); err != nil {
		return Recorded{}, err
	}
	if signed.BlockerID != e.Subject || signed.Customer != e.Customer {
		return Recorded{}, malformedf("the signature names another blocker or customer")
	}
	plain, err := keys.Decrypt(ctx, e.Customer, signed.BlockerID, d.Sealed, binding(e.Type, signed))
	if err != nil {
		return Recorded{}, fmt.Errorf("answer: open the answer to %s: %w", e.Subject, err)
	}
	defer clear(plain)
	var s sealedAnswer
	if err := json.Unmarshal(plain, &s); err != nil {
		return Recorded{}, malformedf("the sealed part does not decode")
	}
	a, err := ParseWire(Wire{
		Option: s.Option, Text: s.Text, Level: d.Level, AnsweredBy: d.AnsweredBy,
		AnsweredAt: d.AnsweredAt, ExpiresAt: d.ExpiresAt, Signature: d.Signature,
	})
	if err != nil {
		return Recorded{}, err
	}
	return Recorded{Answer: a, Reason: s.Reason}, nil
}

// binding ties the sealed part to one answer: its event's type, its blocker
// and its signature.
func binding(typ string, a Answer) []byte {
	return append([]byte(typ+"/"+a.BlockerID+"/"), a.Signature...)
}
