package mcptransport

import (
	"encoding/json"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event kinds an agent may subscribe to, as the subscribe tool's
// schema names them, each with the prefix of its events' types. No other
// event reaches a subscriber.
var kindPrefixes = []struct{ kind, prefix string }{
	{"agent", "dev.dispatchyard.agent."},
	{"blocker", "dev.dispatchyard.blocker."},
	{"answer", "dev.dispatchyard.answer."},
}

// kindOf returns the kind of events of type typ, or "" when it is of none.
func kindOf(typ string) string {
	for _, k := range kindPrefixes {
		if rest, ok := strings.CutPrefix(typ, k.prefix); ok && rest != "" {
			return k.kind
		}
	}
	return ""
}

// delivered is one event as a subscriber receives it: the envelope, and
// the data fields known to be safe to send to every agent of the event's
// customer. Position is the event's place in its customer's log, the
// position to resume after.
type delivered struct {
	SubscriptionID string `json:"subscription_id"`
	Position       uint64 `json:"position"`
	Kind           string `json:"kind"`
	Type           string `json:"type"`
	ID             string `json:"id"`
	Subject        string `json:"subject,omitempty"`
	Time           string `json:"time"`
	Actor          string `json:"actor"`
	Data           any    `json:"data,omitempty"`
}

// The data subscribers receive of each event type the broker knows. Each
// is an allowlist: a field the event gains later is not sent until it is
// added here. Times are passed on as the event holds them, RFC 3339.
type (
	sessionRegistered struct {
		SessionID        string `json:"session_id"`
		Agent            string `json:"agent"`
		Label            string `json:"label"`
		HeartbeatSeconds int64  `json:"heartbeat_seconds"`
		StaleAt          string `json:"stale_at"`
	}
	sessionHeartbeat struct {
		SessionID string `json:"session_id"`
		Doing     string `json:"doing"`
		StaleAt   string `json:"stale_at"`
	}
	sessionStale struct {
		SessionID string `json:"session_id"`
		StaleAt   string `json:"stale_at"`
	}
	// blockerRaised is a raised blocker's clear fields, without the sealed
	// content (question, options, what it holds up, evidence) and without
	// its ciphertext: see the subscribe tool's notes.
	blockerRaised struct {
		BlockerID string  `json:"blocker_id"`
		SessionID string  `json:"session_id"`
		Agent     string  `json:"agent"`
		Level     string  `json:"level"`
		Deadline  *string `json:"deadline,omitempty"`
	}
)

// deliveredOf returns e as subscription sub delivers it, as an event of
// kind.
func deliveredOf(sub, kind string, e eventlog.Event) delivered {
	return delivered{
		SubscriptionID: sub, Position: e.Seq, Kind: kind, Type: e.Type, ID: e.ID,
		Subject: e.Subject, Time: timestamp(e.Time), Actor: e.Actor, Data: dataOf(e),
	}
}

// dataOf returns the fields of e's data that subscribers may receive, or
// nil for an event of a type, or a version, the broker does not know, or
// whose data does not decode.
func dataOf(e eventlog.Event) any {
	if e.SchemaVersion != 1 {
		return nil
	}
	switch e.Type {
	case agentsession.TypeRegistered:
		return decodeAs[sessionRegistered](e.Data)
	case agentsession.TypeHeartbeat:
		return decodeAs[sessionHeartbeat](e.Data)
	case agentsession.TypeStale:
		return decodeAs[sessionStale](e.Data)
	case blocker.RaisedType:
		return decodeAs[blockerRaised](e.Data)
	}
	return nil
}

// decodeAs decodes data into a T, dropping the fields T does not have, and
// returns nil when data is not a JSON object.
func decodeAs[T any](data []byte) any {
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return nil
	}
	return &v
}
