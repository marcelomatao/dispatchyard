// Package judgment answers the blockers that no rule covers and whose level
// a model may answer, A and B. It batches them into digests, has the
// judgment agent (package agent), a process that can reach nothing, judge
// each digest, makes the model calls that the agent asks for through the
// model-account plugin, and records the answers the agent proposes once code
// has checked them, signed as the judgment agent's. What the agent is not
// sure of waits for a person.
//
// People steer it with notes, which this package keeps in the customer's
// log, sealed, and puts in every digest; one of level A holds the rules in force too.
package judgment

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
// Subject is always "judgment".
const (
	// NotesType records new notes, which take the place of the ones before:
	// {"version", "sealed"}. Versions count from 1. The Actor is the person
	// who wrote them, as "person:<name>".
	NotesType = "dev.dispatchyard.judgment.notes"
	// JudgedType records one digest, by the broker: "calls", the calls to a
	// model it took, each {"account", "model", "outcome", "input_tokens",
	// "cached_input_tokens", "output_tokens"}, and "blockers", the ids of the
	// blockers it judged, which are not judged again. A digest that failed
	// midway has its calls only, and a blocker too long to judge no calls.
	JudgedType = "dev.dispatchyard.judgment.judged"
)

const (
	schemaVersion = 1
	eventSource   = "/judgment"
	subject       = "judgment"
	personActor   = "person:"
	brokerActor   = "broker"
)

// ErrMalformed is returned for an event this build cannot read, or one that
// does not fit the log before it.
var ErrMalformed = errors.New("judgment: malformed event")

// notesData is the data of a NotesType event.
type notesData struct {
	Version int `json:"version"`
	// Sealed is the notes, sealed with the customer's key.
	Sealed []byte `json:"sealed"`
}

// judgedData is the data of a JudgedType event.
type judgedData struct {
	Blockers []string `json:"blockers,omitempty"`
	Calls    []Call   `json:"calls,omitempty"`
}

// How a call to a model ended.
const (
	Done       = "done"
	Refused    = "refused"
	Unfinished = "unfinished"
	Failed     = "failed"
)

// Call is one call to a model: with which account, which model, how it
// ended, and the tokens it took. Input tokens include the cached ones.
type Call struct {
	Account           string `json:"account"`
	Model             string `json:"model"`
	Outcome           string `json:"outcome"`
	InputTokens       uint64 `json:"input_tokens"`
	CachedInputTokens uint64 `json:"cached_input_tokens"`
	OutputTokens      uint64 `json:"output_tokens"`
}

func newEvent(c eventlog.CustomerID, typ, actor string, data any, at time.Time) (eventlog.Event, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("judgment: encode: %w", err)
	}
	e := eventlog.Event{
		ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: subject, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
	if err := e.Validate(); err != nil {
		return eventlog.Event{}, fmt.Errorf("judgment: %w", err)
	}
	return e, nil
}

// CallsOf returns the model calls of a JudgedType event.
func CallsOf(e eventlog.Event) ([]Call, error) {
	d, err := readJudged(e)
	return d.Calls, err
}

func readJudged(e eventlog.Event) (judgedData, error) {
	var d judgedData
	if err := decode(e, &d); err != nil {
		return d, err
	}
	if e.Actor != brokerActor {
		return d, malformedf(e, "the actor is not the broker")
	}
	return d, nil
}

func readNotes(e eventlog.Event) (d notesData, by string, err error) {
	if err := decode(e, &d); err != nil {
		return d, "", err
	}
	by, ok := strings.CutPrefix(e.Actor, personActor)
	if !ok || by == "" || len(d.Sealed) == 0 {
		return d, "", malformedf(e, "it holds no notes, or no person wrote them")
	}
	return d, by, nil
}

func decode(e eventlog.Event, into any) error {
	if e.SchemaVersion != schemaVersion {
		return malformedf(e, "data version %d; this build reads %d", e.SchemaVersion, schemaVersion)
	}
	if err := json.Unmarshal(e.Data, into); err != nil {
		return malformedf(e, "the data does not decode")
	}
	return nil
}

func malformedf(e eventlog.Event, format string, args ...any) error {
	return fmt.Errorf("%w: %s at %d: "+format, append([]any{ErrMalformed, e.Type, e.Seq}, args...)...)
}
