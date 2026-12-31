package blocker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// RaisedType is the CloudEvents type of the event that records a raised
// blocker. Its Subject is the blocker's id and its Data is JSON, version 1.
const RaisedType = "dev.dispatchyard.blocker.raised"

// AnsweredType is the CloudEvents type of the event that records a signed
// answer to a blocker; package answer writes it. Its Subject is the
// blocker's id, and its Data is JSON, version 1, with the blocker's id in
// blocker_id. A blocker has at most one.
const AnsweredType = "dev.dispatchyard.answer.recorded"

// ReversedType is the CloudEvents type of the event that records a person's
// answer in place of the one a blocker had; package answer writes it. Its
// Subject and Data are an AnsweredType event's, and it may follow one, or
// another reversal, of the same blocker.
const ReversedType = "dev.dispatchyard.answer.reversed"

const (
	raisedVersion   = 1
	answeredVersion = 1
	eventSource     = "/blocker"
)

// ErrForbidden is returned by Open when the reader is not of the blocker's
// customer.
var ErrForbidden = errors.New("blocker: the reader is not of the blocker's customer")

// Sealer seals a customer's sensitive fields; *sealing.Keyring is one.
type Sealer interface {
	Encrypt(ctx context.Context, customer eventlog.CustomerID, record string, plaintext, binding []byte) ([]byte, error)
}

// Opener opens what a Sealer sealed; *sealing.Keyring is one.
type Opener interface {
	Decrypt(ctx context.Context, customer eventlog.CustomerID, record string, sealed, binding []byte) ([]byte, error)
}

// Caller is the checked agent raising a blocker, as the transport knows it.
type Caller struct {
	Agent    string
	Customer eventlog.CustomerID
}

// Intake checks, masks and seals the blockers agents raise.
type Intake struct {
	keys Sealer
	now  func() time.Time
}

// NewIntake returns an Intake that seals with keys and reads the time from now.
func NewIntake(keys Sealer, now func() time.Time) *Intake {
	return &Intake{keys: keys, now: now}
}

// Raise checks every field of input, masks the secrets in its free text,
// seals the sensitive fields with the caller's customer key and returns the
// blocker and the event that records it. The event is not yet in a chain:
// the caller seals it after its customer's head and appends it. Input
// problems return an error matching ErrInvalid, whose message holds none of
// the input's text.
func (in *Intake) Raise(ctx context.Context, caller Caller, input Input) (Blocker, eventlog.Event, error) {
	if caller.Agent == "" || caller.Customer == "" {
		return Blocker{}, eventlog.Event{}, invalidf("the caller has no agent or no customer")
	}
	now := in.now().UTC()
	c, err := check(input, now)
	if err != nil {
		return Blocker{}, eventlog.Event{}, err
	}
	b := Blocker{
		ID: "blk_" + rand.Text(), Customer: caller.Customer, Agent: caller.Agent,
		SessionID: input.SessionID, Level: c.level, RaisedAt: now, Deadline: c.deadline,
		Question: mask.Mask(input.Question), HoldsUp: mask.Mask(input.HoldsUp),
	}
	if input.Kind != nil {
		b.Kind = mask.Mask(*input.Kind)
	}
	if input.Repo != nil {
		b.Repo = mask.Mask(*input.Repo)
	}
	for _, o := range input.Options {
		b.Options = append(b.Options, mask.Mask(o))
	}
	if i, j, ok := repeated(b.Options); ok {
		return Blocker{}, eventlog.Event{}, invalidf("options[%d] and options[%d] are the same once secrets are masked", j, i)
	}
	for i, ev := range input.Evidence {
		e := Evidence{SeenAt: c.seenAt[i], Text: mask.Mask(ev.Text)}
		if ev.Source != nil {
			e.Source = mask.Mask(*ev.Source)
		}
		b.Evidence = append(b.Evidence, e)
	}
	e, err := in.record(ctx, b)
	if err != nil {
		return Blocker{}, eventlog.Event{}, err
	}
	return b, e, nil
}

// record seals b's sensitive fields and returns the event that holds it.
func (in *Intake) record(ctx context.Context, b Blocker) (eventlog.Event, error) {
	plain, err := json.Marshal(sealedOf(b))
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("blocker: encode: %w", err)
	}
	sealed, err := in.keys.Encrypt(ctx, b.Customer, b.ID, plain, binding(b.ID))
	clear(plain)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("blocker: seal: %w", err)
	}
	data, err := json.Marshal(clearOf(b, sealed))
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("blocker: encode: %w", err)
	}
	if len(data) > eventlog.MaxDataSize {
		return eventlog.Event{}, invalidf("the blocker is %d bytes once sealed, over the log's %d",
			len(data), eventlog.MaxDataSize)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: RaisedType, Subject: b.ID,
		Time: b.RaisedAt, DataContentType: "application/json", Data: data,
		Customer: b.Customer, Actor: "agent:" + b.Agent, SchemaVersion: raisedVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return e, nil
}

// Open reads a blocker back from the event Raise made, for a reader of
// customer reader. It returns ErrForbidden for a reader of another customer,
// ErrMalformed for an event Raise did not make, and the sealing package's
// errors, such as sealing.ErrKeyDestroyed, when the content does not open.
func Open(ctx context.Context, keys Opener, reader eventlog.CustomerID, e eventlog.Event) (Blocker, error) {
	if reader == "" || reader != e.Customer {
		return Blocker{}, ErrForbidden
	}
	if e.Type != RaisedType || e.SchemaVersion != raisedVersion {
		return Blocker{}, fmt.Errorf("%w: type %q version %d", ErrMalformed, e.Type, e.SchemaVersion)
	}
	var cf clearFields
	if err := json.Unmarshal(e.Data, &cf); err != nil || cf.BlockerID != e.Subject {
		return Blocker{}, fmt.Errorf("%w: the data does not decode or names another blocker", ErrMalformed)
	}
	plain, err := keys.Decrypt(ctx, e.Customer, cf.BlockerID, cf.Sealed, binding(cf.BlockerID))
	if err != nil {
		return Blocker{}, fmt.Errorf("blocker: open %s: %w", cf.BlockerID, err)
	}
	defer clear(plain)
	var sf sealedFields
	if err := json.Unmarshal(plain, &sf); err != nil || len(sf.Evidence) != len(cf.EvidenceSeenAt) {
		return Blocker{}, fmt.Errorf("%w: the sealed content does not decode", ErrMalformed)
	}
	return blockerOf(e, cf, sf)
}

// binding ties sealed content to one blocker's raised event, so it does not
// open anywhere else.
func binding(id string) []byte { return []byte(RaisedType + "/" + id) }

// repeated returns the first pair of equal strings in s.
func repeated(s []string) (i, j int, ok bool) {
	seen := make(map[string]int, len(s))
	for i, v := range s {
		if j, ok := seen[v]; ok {
			return i, j, true
		}
		seen[v] = i
	}
	return 0, 0, false
}
