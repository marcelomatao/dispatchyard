package feed

import (
	"strconv"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// SpecVersion is the version of CloudEvents that CloudEvent follows.
const SpecVersion = "1.0"

// CloudEvent is an event in the JSON form of CloudEvents 1.0, structured
// mode: the event's own CloudEvents attributes, its data as Data allows
// it, and two extension attributes that place it in the log. The actor,
// which may name a person, and the chain's hashes are not sent.
type CloudEvent struct {
	SpecVersion     string `json:"specversion"`
	ID              string `json:"id"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Subject         string `json:"subject,omitempty"`
	Time            string `json:"time"`
	DataContentType string `json:"datacontenttype"`
	Data            any    `json:"data,omitempty"`
	// Customer is the customer whose log holds the event.
	Customer string `json:"dycustomer"`
	// Seq is the event's place in its customer's log, in decimal: a
	// CloudEvents integer is 32 bits, too few for a position.
	Seq string `json:"dyseq"`
}

// CloudEventOf returns e as a CloudEvent. Its data is always JSON; an event
// whose data the feed may not send has none.
func CloudEventOf(e eventlog.Event) CloudEvent {
	return CloudEvent{
		SpecVersion: SpecVersion, ID: e.ID, Source: e.Source, Type: e.Type, Subject: e.Subject,
		Time: e.Time.UTC().Format(time.RFC3339Nano), DataContentType: "application/json", Data: Data(e),
		Customer: string(e.Customer), Seq: strconv.FormatUint(e.Seq, 10),
	}
}
