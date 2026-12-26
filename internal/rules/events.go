package rules

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1). The
// Subject is the rule's id, the Actor the person as "person:<name>", and
// the Time when they did it.
const (
	// ProposedType records a version of a rule that waits to be confirmed:
	// {"rule_id", "version", "sealed"}. Versions count from 1. It takes the
	// place of a version of the rule that waits already.
	ProposedType = "dev.dispatchyard.rule.proposed"
	// ConfirmedType puts the waiting version in force, in place of the one
	// before it: {"rule_id", "version"}.
	ConfirmedType = "dev.dispatchyard.rule.confirmed"
	// RejectedType drops the waiting version: {"rule_id", "version"}.
	RejectedType = "dev.dispatchyard.rule.rejected"
	// RemovedType ends the rule, whatever is in force or waits:
	// {"rule_id"}.
	RemovedType = "dev.dispatchyard.rule.removed"
)

const (
	schemaVersion = 1
	eventSource   = "/rules"
	personActor   = "person:"
)

// ErrMalformed is returned for a rule's event this build cannot read, or
// one the log holds out of order, such as a confirmation of a version that
// does not wait.
var ErrMalformed = errors.New("rules: malformed event")

// eventData is the data of all four types; each uses its own fields.
type eventData struct {
	ID      string `json:"rule_id"`
	Version int    `json:"version,omitempty"`
	// Sealed is the Rule as JSON, sealed with the customer's key.
	Sealed []byte `json:"sealed,omitempty"`
}

func newEvent(c eventlog.CustomerID, typ string, d eventData, by string, at time.Time) (eventlog.Event, error) {
	if by == "" {
		return eventlog.Event{}, errors.New("rules: the event names no person")
	}
	b, err := json.Marshal(d)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("rules: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: d.ID, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: personActor + by,
		SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("rules: %w", err)
	}
	return e, nil
}

// readEvent returns a rule event's data and the person who made it.
func readEvent(e eventlog.Event) (eventData, string, error) {
	var d eventData
	if e.SchemaVersion != schemaVersion {
		return d, "", malformedf(e, "data version %d; this build reads %d", e.SchemaVersion, schemaVersion)
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || d.ID == "" || d.ID != e.Subject {
		return d, "", malformedf(e, "the data does not decode or names another rule")
	}
	if e.Type == ProposedType && len(d.Sealed) == 0 {
		return d, "", malformedf(e, "the proposal holds no rule")
	}
	by, ok := strings.CutPrefix(e.Actor, personActor)
	if !ok || by == "" {
		return d, "", malformedf(e, "the actor is not a person")
	}
	return d, by, nil
}

// binding ties a sealed rule to one version of one rule, so it does not open
// as any other.
func binding(id string, version int) []byte {
	return fmt.Appendf(nil, "%s/%s/%d", ProposedType, id, version)
}

func malformedf(e eventlog.Event, format string, args ...any) error {
	return fmt.Errorf("%w: %s at %d: "+format, append([]any{ErrMalformed, e.Type, e.Seq}, args...)...)
}
