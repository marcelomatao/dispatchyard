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
// Subject is the rule's id, the Actor the person as "person:<name>", or
// "broker" for a proposal the broker makes, and the Time when they did it.
const (
	// ProposedType records a version of a rule that waits to be confirmed:
	// {"rule_id", "version", "sealed"}, and "answers", the ids of the
	// blockers whose answers it comes from, when the broker proposes it.
	// Versions count from 1. It takes the place of a version of the rule
	// that waits already.
	ProposedType = "dev.dispatchyard.rule.proposed"
	// ConfirmedType puts the waiting version in force, in place of the one
	// before it: {"rule_id", "version"}.
	ConfirmedType = "dev.dispatchyard.rule.confirmed"
	// RejectedType drops the waiting version: {"rule_id", "version"}.
	RejectedType = "dev.dispatchyard.rule.rejected"
	// RemovedType ends the rule, whatever is in force or waits:
	// {"rule_id"}.
	RemovedType = "dev.dispatchyard.rule.removed"
	// RolledBackType puts the version that was in force before back in
	// force, in place of the one that is or was dropped: {"rule_id",
	// "version"}.
	RolledBackType = "dev.dispatchyard.rule.rolled-back"
)

const (
	schemaVersion = 1
	eventSource   = "/rules"
	personActor   = "person:"
	brokerActor   = "broker"
)

// ErrMalformed is returned for a rule's event this build cannot read, or
// one the log holds out of order, such as a confirmation of a version that
// does not wait.
var ErrMalformed = errors.New("rules: malformed event")

// eventData is the data of all five types; each uses its own fields.
type eventData struct {
	ID      string `json:"rule_id"`
	Version int    `json:"version,omitempty"`
	// Sealed is the Rule as JSON, sealed with the customer's key.
	Sealed []byte `json:"sealed,omitempty"`
	// Answers are the blockers whose answers the broker proposes it from.
	Answers []string `json:"answers,omitempty"`
}

// newEvent returns the event of a change by the person by, or by the broker
// when by is empty, which only proposes.
func newEvent(c eventlog.CustomerID, typ string, d eventData, by string, at time.Time) (eventlog.Event, error) {
	actor := personActor + by
	if by == "" {
		actor = brokerActor
	}
	if by == "" && typ != ProposedType {
		return eventlog.Event{}, errors.New("rules: the event names no person")
	}
	b, err := json.Marshal(d)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("rules: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: d.ID, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: actor,
		SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("rules: %w", err)
	}
	return e, nil
}

// readEvent returns a rule event's data and the person who made it, "" for
// a proposal of the broker's.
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
	if e.Type == ProposedType && e.Actor == brokerActor {
		return d, "", nil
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
