// Package learned keeps the values that the learning loops learn from the
// log, such as how much memory one kind of step needs. Each value is an
// event of its own in the customer's log, with a version and with how much
// data stands behind it, and an admin can put the version before it back.
// The package gives a value no meaning: the loop that writes one and the
// code that uses it share its form.
package learned

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1). The
// Subject is the loop's name.
const (
	// LearnedType puts a new version of a value in force, by the broker:
	// {"of", "version", "value", "runs", "why"}. "of" is what the value is
	// about, in the loop's own terms, such as a step's kind, repository and
	// command; "runs" is how many runs it was learned from.
	LearnedType = "dev.dispatchyard.learned.value"
	// RolledBackType takes version "version" out of force, by an admin, and
	// puts the one before it back, or none: {"of", "version"}.
	RolledBackType = "dev.dispatchyard.learned.rolled-back"
)

const (
	schemaVersion = 1
	eventSource   = "/learned"
	brokerActor   = "broker"
	personActor   = "person:"
)

// ErrMalformed is a learned value's event in the log that this build cannot
// read, or that does not follow from the ones before it.
var ErrMalformed = errors.New("learned: malformed event")

type eventData struct {
	Of      []string        `json:"of"`
	Version int             `json:"version"`
	Value   json.RawMessage `json:"value,omitempty"`
	Runs    int             `json:"runs,omitempty"`
	Why     string          `json:"why,omitempty"`
}

// newEvent returns the event of a change to a value of loop, by the person
// by, or by the broker when by is empty.
func newEvent(c eventlog.CustomerID, typ, loop, by string, d eventData, at time.Time) (eventlog.Event, error) {
	actor := personActor + by
	if by == "" {
		actor = brokerActor
	}
	b, err := json.Marshal(d)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("learned: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: loop, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("learned: %w", err)
	}
	return e, nil
}

// readEvent returns a learned value's event's data and the person who made
// it, "" for the broker.
func readEvent(e eventlog.Event) (eventData, string, error) {
	var d eventData
	if e.SchemaVersion != schemaVersion {
		return d, "", malformedf(e, "data version %d; this build reads %d", e.SchemaVersion, schemaVersion)
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || len(d.Of) == 0 || d.Version < 1 {
		return d, "", malformedf(e, "the data does not decode, or names no value")
	}
	if e.Type == LearnedType {
		if e.Actor != brokerActor || d.Runs < 1 || len(bytes.TrimSpace(d.Value)) == 0 {
			return d, "", malformedf(e, "a value that the broker did not learn from a run")
		}
		return d, "", nil
	}
	by, ok := strings.CutPrefix(e.Actor, personActor)
	if !ok || by == "" {
		return d, "", malformedf(e, "the actor is not a person")
	}
	return d, by, nil
}

func malformedf(e eventlog.Event, format string, args ...any) error {
	return fmt.Errorf("%w: %s at %d: "+format, append([]any{ErrMalformed, e.Type, e.Seq}, args...)...)
}
