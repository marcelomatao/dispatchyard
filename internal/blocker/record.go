package blocker

import (
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrMalformed is returned for an event that is not a raised blocker this
// package wrote.
var ErrMalformed = errors.New("blocker: not a well-formed raised blocker event")

// Blocker is a raised blocker, with its free text masked.
type Blocker struct {
	ID        string
	Customer  eventlog.CustomerID
	Agent     string
	SessionID string
	Level     Level
	RaisedAt  time.Time
	Deadline  time.Time // zero when none was given
	Question  string
	Options   []string // nil when none were given
	HoldsUp   string
	Evidence  []Evidence
	// Kind and Repo are what a rule is matched on; empty when the agent
	// gave none.
	Kind, Repo string
}

// Evidence is one piece of a blocker's evidence. Source is empty when none
// was given.
type Evidence struct {
	SeenAt       time.Time
	Text, Source string
}

// clearFields is the Data of a raised event, version 1: the fields kept in
// clear for indexing, routing and deadlines, and the sealed rest.
type clearFields struct {
	BlockerID      string      `json:"blocker_id"`
	SessionID      string      `json:"session_id"`
	Agent          string      `json:"agent"`
	Level          string      `json:"level"`
	Deadline       *time.Time  `json:"deadline,omitempty"`
	EvidenceSeenAt []time.Time `json:"evidence_seen_at,omitempty"`
	// Sealed is sealedFields as JSON, sealed with the customer's key.
	Sealed []byte `json:"sealed"`
}

// sealedFields are the fields that may hold anything the agent saw, masked.
type sealedFields struct {
	Question string           `json:"question"`
	Options  []string         `json:"options,omitempty"`
	HoldsUp  string           `json:"holds_up"`
	Evidence []sealedEvidence `json:"evidence,omitempty"`
	Kind     string           `json:"kind,omitempty"`
	Repo     string           `json:"repo,omitempty"`
}

// sealedEvidence is the sealed part of one piece of evidence; its time is in
// clearFields.EvidenceSeenAt at the same index.
type sealedEvidence struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

func sealedOf(b Blocker) sealedFields {
	s := sealedFields{Question: b.Question, Options: b.Options, HoldsUp: b.HoldsUp, Kind: b.Kind, Repo: b.Repo}
	for _, ev := range b.Evidence {
		s.Evidence = append(s.Evidence, sealedEvidence{Text: ev.Text, Source: ev.Source})
	}
	return s
}

func clearOf(b Blocker, sealed []byte) clearFields {
	c := clearFields{
		BlockerID: b.ID, SessionID: b.SessionID, Agent: b.Agent,
		Level: b.Level.String(), Sealed: sealed,
	}
	if !b.Deadline.IsZero() {
		c.Deadline = &b.Deadline
	}
	for _, ev := range b.Evidence {
		c.EvidenceSeenAt = append(c.EvidenceSeenAt, ev.SeenAt)
	}
	return c
}

// blockerOf joins an event's clear and sealed fields back into a Blocker.
func blockerOf(e eventlog.Event, c clearFields, s sealedFields) (Blocker, error) {
	level, err := ParseLevel(c.Level)
	if err != nil {
		return Blocker{}, fmt.Errorf("%w: level", ErrMalformed)
	}
	b := Blocker{
		ID: c.BlockerID, Customer: e.Customer, Agent: c.Agent, SessionID: c.SessionID,
		Level: level, RaisedAt: e.Time.UTC(), Question: s.Question, Options: s.Options, HoldsUp: s.HoldsUp,
		Kind: s.Kind, Repo: s.Repo,
	}
	if c.Deadline != nil {
		b.Deadline = c.Deadline.UTC()
	}
	for i, ev := range s.Evidence {
		b.Evidence = append(b.Evidence, Evidence{SeenAt: c.EvidenceSeenAt[i].UTC(), Text: ev.Text, Source: ev.Source})
	}
	return b, nil
}
