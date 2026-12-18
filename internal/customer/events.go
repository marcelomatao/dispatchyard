// Package customer keeps the broker's customers. Every record belongs to
// one customer, whose log is apart from every other's (Postgres row-level
// security keeps it so) and whose sensitive fields are sealed with a key of
// its own. A broker's settings name some customers already: "local" in
// local mode, and the customers of the registered agents in cluster mode.
// An admin creates others through the admin API.
//
// The customers created are kept in a log of their own, Registry, as
// events, so brokers sharing a log agree on them. Creating a customer makes
// its key, records it in the registry, and opens its own log with an event
// that says who created it.
package customer

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Registry is the log the created customers are recorded in. Its id starts
// with "_", which no customer created here may, so it is no customer's.
const Registry eventlog.CustomerID = "_customers"

// The event types, with the JSON data {"customer", "by"} (version 1). The
// Subject is the customer's id and the Actor the admin as "person:<name>".
const (
	// CreatedType records a customer in Registry's log.
	CreatedType = "dev.dispatchyard.customer.created"
	// OpenedType is the first event of a created customer's own log.
	OpenedType = "dev.dispatchyard.customer.opened"
)

const (
	schemaVersion = 1
	eventSource   = "/customers"
)

var (
	// ErrInvalid is returned for an id that is not one.
	ErrInvalid = errors.New("customer: invalid id")
	// ErrMalformed is returned for a registry event this build cannot read.
	ErrMalformed = errors.New("customer: malformed event")
)

// Customer is one customer. A customer the settings name is Configured and
// has no creation time or creator.
type Customer struct {
	ID         eventlog.CustomerID `json:"id"`
	CreatedAt  time.Time           `json:"created_at"`
	CreatedBy  string              `json:"created_by"`
	Configured bool                `json:"configured,omitempty"`
}

func newEvent(log eventlog.CustomerID, typ string, c Customer) (eventlog.Event, error) {
	data, err := json.Marshal(createdData{Customer: c.ID, By: c.CreatedBy})
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("customer: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: string(c.ID), Time: c.CreatedAt,
		DataContentType: "application/json", Data: data, Customer: log, Actor: "person:" + c.CreatedBy,
		SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return e, nil
}

// createdData is the Data of CreatedType and OpenedType, version 1.
type createdData struct {
	Customer eventlog.CustomerID `json:"customer"`
	By       string              `json:"by"`
}
