package customer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ImportedType is the event appended after a log that came from another
// broker, with the JSON data {"events", "head"}: how many events came, and
// the hash of the last one in hex. The Actor is "operator".
const ImportedType = "dev.dispatchyard.customer.imported"

type importedData struct {
	Events uint64 `json:"events"`
	Head   string `json:"head"`
}

// NewImported returns the event that says customer c's log up to head came
// from another broker, not sealed yet.
func NewImported(c eventlog.CustomerID, head eventlog.Anchor, at time.Time) (eventlog.Event, error) {
	data, err := json.Marshal(importedData{Events: head.Seq, Head: hex.EncodeToString(head.Hash[:])})
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("customer: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: ImportedType, Subject: string(c), Time: timeOf(at),
		DataContentType: "application/json", Data: data, Customer: c, Actor: "operator", SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return e, nil
}
