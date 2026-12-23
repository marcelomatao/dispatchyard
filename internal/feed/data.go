package feed

import (
	"encoding/json"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// The data followers receive of each event type the broker knows. Each is
// an allowlist: a field the event gains later is not sent until it is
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
	// its ciphertext.
	blockerRaised struct {
		BlockerID string  `json:"blocker_id"`
		SessionID string  `json:"session_id"`
		Agent     string  `json:"agent"`
		Level     string  `json:"level"`
		Deadline  *string `json:"deadline,omitempty"`
	}
	// leaseRequested is a requested lease without its step's repository
	// and command, which are for the board.
	leaseRequested struct {
		LeaseID   string `json:"lease_id"`
		SessionID string `json:"session_id"`
		Agent     string `json:"agent"`
		Step      struct {
			Kind    string `json:"kind"`
			Urgency string `json:"urgency,omitempty"`
		} `json:"step"`
	}
	leaseReason struct {
		LeaseID string `json:"lease_id"`
		Reason  string `json:"reason"`
	}
	leaseGranted struct {
		LeaseID  string `json:"lease_id"`
		Machine  string `json:"machine"`
		Account  string `json:"account"`
		LapsesAt string `json:"lapses_at"`
	}
	leaseOnly struct {
		LeaseID string `json:"lease_id"`
	}
)

// Data returns the fields of e's data that followers may receive, or nil
// for an event of a type, or a version, the broker does not know, or whose
// data does not decode.
func Data(e eventlog.Event) any {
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
	case lease.TypeRequested:
		return decodeAs[leaseRequested](e.Data)
	case lease.TypeQueued, lease.TypeReleased, lease.TypeTakenBack:
		return decodeAs[leaseReason](e.Data)
	case lease.TypeGranted:
		return decodeAs[leaseGranted](e.Data)
	case lease.TypeStarted:
		return decodeAs[leaseOnly](e.Data)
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
