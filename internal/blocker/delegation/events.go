package delegation

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1). The
// Subject is the delegation's id, the Actor the admin as "person:<name>",
// and the Time when it was granted or revoked.
const (
	// GrantedType records a delegation: {"delegation_id", "agent",
	// "max_level" ("A" to "D"), "agents" (the scope), "expires_at"}.
	GrantedType = "dev.dispatchyard.delegation.granted"
	// RevokedType ends one: {"delegation_id"}.
	RevokedType = "dev.dispatchyard.delegation.revoked"
)

const (
	schemaVersion = 1
	eventSource   = "/delegations"
	personActor   = "person:"
	timeLayout    = "2006-01-02T15:04:05Z"
)

// ErrMalformed is returned for a delegation event this build cannot read,
// or one the log holds out of order, such as a revocation of a delegation
// never granted.
var ErrMalformed = errors.New("delegation: malformed event")

type grantedData struct {
	ID        string   `json:"delegation_id"`
	Agent     string   `json:"agent"`
	MaxLevel  string   `json:"max_level"`
	Agents    []string `json:"agents"`
	ExpiresAt string   `json:"expires_at"`
}

type revokedData struct {
	ID string `json:"delegation_id"`
}

// grantedEvent returns the event that records d.
func grantedEvent(d Delegation) (eventlog.Event, error) {
	if !validLevel(d.MaxLevel) {
		return eventlog.Event{}, fmt.Errorf("delegation: level %s is not one of A to D", d.MaxLevel)
	}
	return newEvent(d.Customer, GrantedType, d.ID, d.By, d.GrantedAt, grantedData{
		ID: d.ID, Agent: d.Agent, MaxLevel: d.MaxLevel.String(), Agents: d.Scope.Agents,
		ExpiresAt: d.ExpiresAt.UTC().Format(timeLayout),
	})
}

// revokedEvent returns the event that records admin by revoking customer
// c's delegation id at at.
func revokedEvent(c eventlog.CustomerID, id, by string, at time.Time) (eventlog.Event, error) {
	return newEvent(c, RevokedType, id, by, at, revokedData{ID: id})
}

func newEvent(c eventlog.CustomerID, typ, id, by string, at time.Time, data any) (eventlog.Event, error) {
	if by == "" {
		return eventlog.Event{}, errors.New("delegation: the event names no admin")
	}
	b, err := json.Marshal(data)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("delegation: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: id, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: personActor + by,
		SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("delegation: %w", err)
	}
	return e, nil
}

// readGranted returns the delegation e records.
func readGranted(e eventlog.Event) (Delegation, error) {
	by, err := readEvent(e)
	if err != nil {
		return Delegation{}, err
	}
	var d grantedData
	if err := json.Unmarshal(e.Data, &d); err != nil || d.ID != e.Subject {
		return Delegation{}, malformedf(e, "the data does not decode or names another delegation")
	}
	l, err := blocker.ParseLevel(d.MaxLevel)
	if err != nil {
		return Delegation{}, malformedf(e, "the level is not one")
	}
	expires, err := time.Parse(timeLayout, d.ExpiresAt)
	if err != nil {
		return Delegation{}, malformedf(e, "the expiry is not a time")
	}
	return Delegation{
		ID: d.ID, Customer: e.Customer, Agent: d.Agent, MaxLevel: l, Scope: Scope{Agents: d.Agents},
		By: by, GrantedAt: e.Time.UTC(), ExpiresAt: expires,
	}, nil
}

// readRevoked returns the id of the delegation e revokes and the admin who
// revoked it.
func readRevoked(e eventlog.Event) (id, by string, err error) {
	if by, err = readEvent(e); err != nil {
		return "", "", err
	}
	var d revokedData
	if err := json.Unmarshal(e.Data, &d); err != nil || d.ID != e.Subject {
		return "", "", malformedf(e, "the data does not decode or names another delegation")
	}
	return d.ID, by, nil
}

// readEvent checks e's version and returns the admin who made it.
func readEvent(e eventlog.Event) (string, error) {
	if e.SchemaVersion != schemaVersion {
		return "", malformedf(e, "data version %d; this build reads %d", e.SchemaVersion, schemaVersion)
	}
	by, ok := strings.CutPrefix(e.Actor, personActor)
	if !ok || by == "" {
		return "", malformedf(e, "the actor is not a person")
	}
	return by, nil
}

func validLevel(l blocker.Level) bool { return l >= blocker.LevelA && l <= blocker.LevelD }

func malformedf(e eventlog.Event, format string, args ...any) error {
	return fmt.Errorf("%w: %s at %d: "+format, append([]any{ErrMalformed, e.Type, e.Seq}, args...)...)
}
