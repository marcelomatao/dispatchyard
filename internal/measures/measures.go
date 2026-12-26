// Package measures computes how well the broker is doing, by the seven
// measures people judge it by, from one customer's event log: how many
// model calls coordination costs, how long agents sit blocked, how many
// blockers are answered without a person and how many answers are later
// reversed, how many agent sessions are killed for memory, how much model
// quota is left unused and how busy the machines are while work waits.
//
// A measure whose events the log does not hold yet says what will feed it,
// and a measure with no events in its window has no value, which is not a
// value of zero. The package knows no transport.
package measures

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
)

// The measures' keys, in the order Compute returns them.
const (
	CoordinationCalls       = "coordination-calls"
	BlockedTime             = "blocked-time"
	AnsweredWithoutPerson   = "answered-without-person"
	AnswersReversed         = "answers-reversed"
	SessionsKilledForMemory = "sessions-killed-for-memory"
	QuotaUnused             = "quota-unused"
	MachineUseQueued        = "machine-use-queued"
)

// Direction is the way a measure should move when the broker does better.
type Direction uint8

// The directions.
const (
	Down Direction = iota + 1
	Up
	Zero // it should stay at zero
)

var directionNames = [...]string{Down: "down", Up: "up", Zero: "zero"}

// String returns "down", "up" or "zero", or "" for no direction.
func (d Direction) String() string {
	if d < Down || d > Zero {
		return ""
	}
	return directionNames[d]
}

// Unit is what a measure's Value counts.
type Unit uint8

// The units.
const (
	Seconds Unit = iota + 1 // a length of time
	Share                   // a fraction, from 0 to 1
	PerHour                 // a count in each hour
	Count                   // a count
)

// Window is the span a measure covers: from From, inclusive, to To,
// exclusive, by the time of the events it counts.
type Window struct{ From, To time.Time }

// contains reports whether t is in the window.
func (w Window) contains(t time.Time) bool { return !t.Before(w.From) && t.Before(w.To) }

// Measure is one measure over a window.
type Measure struct {
	Key, Name string
	Direction Direction
	Window    Window
	// HasValue is false when no events in the window stand behind a value;
	// Value is then zero and means nothing.
	HasValue bool
	Value    float64
	Unit     Unit
	// Count is how many of what Of names the value stands on. Of is in the
	// plural, and OfOne in the singular, for a count of one.
	Count int
	Of    string
	OfOne string
	// FedBy names the events that will feed a measure the log has none of
	// yet; it is empty for a measure the log records.
	FedBy string
}

// Basis is how many items the value stands on, as a reader says it:
// "1 blocker answered", "2 blockers answered".
func (m Measure) Basis() string {
	if m.Count == 1 {
		return "1 " + m.OfOne
	}
	return fmt.Sprintf("%d %s", m.Count, m.Of)
}

// Log is what Compute reads of an eventlog.Store.
type Log interface {
	Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error)
	Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error)
}

var _ Log = eventlog.Store(nil)

// readSize is how many events Compute reads at a time.
const readSize = 500

// Compute returns the seven measures of customer c over w, from c's log as
// far as its head when Compute starts. It reads only the events' clear
// fields: their type, subject, actor and time, and the calls of a digest.
func Compute(ctx context.Context, log Log, c eventlog.CustomerID, w Window) ([]Measure, error) {
	head, err := log.Head(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("measures: read the log's head: %w", err)
	}
	t := tally{window: w, raised: make(map[string]time.Time), inWindow: make(map[string]bool)}
	for from := uint64(1); from <= head.Seq; {
		n := min(head.Seq-from+1, readSize)
		evs, err := log.Read(ctx, c, from, int(n)) //nolint:gosec // at most readSize
		if err != nil {
			return nil, fmt.Errorf("measures: read the log from %d: %w", from, err)
		}
		if len(evs) == 0 {
			return nil, fmt.Errorf("measures: the log ends at %d, before its head %d", from-1, head.Seq)
		}
		for _, e := range evs {
			t.add(e)
		}
		from = evs[len(evs)-1].Seq + 1
	}
	if t.badCalls != nil {
		return nil, fmt.Errorf("measures: %w", t.badCalls)
	}
	return t.measures(), nil
}

// tally is what Compute keeps of the events it has read.
type tally struct {
	window   Window
	raised   map[string]time.Time // when each blocker not answered yet was raised
	blocked  []time.Duration      // how long each blocker answered in the window was open
	answers  int                  // answers in the window
	byAgent  int                  // of them, answers given without a person
	inWindow map[string]bool      // the blockers those answers are for
	reversed int                  // of the answers, those a person reversed since
	digests  int                  // digests judged in the window
	calls    int                  // model calls they took
	badCalls error                // the first digest that did not read
}

func (t *tally) add(e eventlog.Event) {
	switch e.Type {
	case blocker.RaisedType:
		t.raised[e.Subject] = e.Time
	case blocker.AnsweredType:
		raised, ok := t.raised[e.Subject]
		delete(t.raised, e.Subject)
		if !t.window.contains(e.Time) {
			return
		}
		t.answers++
		t.inWindow[e.Subject] = true
		if kind, _, _ := strings.Cut(e.Actor, ":"); kind != answer.Person.String() {
			t.byAgent++
		}
		if ok {
			t.blocked = append(t.blocked, max(e.Time.Sub(raised), 0))
		}
	case judgment.JudgedType:
		if !t.window.contains(e.Time) {
			return
		}
		calls, err := judgment.CallsOf(e)
		if t.badCalls == nil {
			t.badCalls = err
		}
		t.digests, t.calls = t.digests+1, t.calls+len(calls)
	case blocker.ReversedType:
		// Once for each answer, however late and however many times.
		if t.inWindow[e.Subject] {
			t.reversed++
			delete(t.inWindow, e.Subject)
		}
	}
}

func (t *tally) measures() []Measure {
	ms := []Measure{
		{Key: CoordinationCalls, Name: "Model calls an hour spent on coordination", Direction: Down,
			Unit: PerHour, Of: "model calls", OfOne: "model call"},
		{Key: BlockedTime, Name: "Median time an agent sits blocked", Direction: Down,
			Unit: Seconds, Of: "blockers answered", OfOne: "blocker answered"},
		{Key: AnsweredWithoutPerson, Name: "Share of blockers answered without a person", Direction: Up,
			Unit: Share, Of: "answers", OfOne: "answer"},
		{Key: AnswersReversed, Name: "Share of answers later reversed", Direction: Down,
			Unit: Share, Of: "answers", OfOne: "answer"},
		{Key: SessionsKilledForMemory, Name: "Agent sessions killed for memory", Direction: Zero,
			Unit: Count, Of: "sessions ended", OfOne: "session ended", FedBy: "session-ended events with their reason, from the node agent"},
		{Key: QuotaUnused, Name: "Model quota left unused at reset", Direction: Down,
			Unit: Share, Of: "quota resets", OfOne: "quota reset", FedBy: "model accounts' quota and reset events"},
		{Key: MachineUseQueued, Name: "Machine use while work is queued", Direction: Up,
			Unit: Share, Of: "machine readings", OfOne: "machine reading", FedBy: "machine use from the node agent, beside the lease queue"},
	}
	for i := range ms {
		ms[i].Window = t.window
	}
	if t.digests > 0 {
		ms[0].HasValue, ms[0].Value, ms[0].Count = true, float64(t.calls)/t.window.To.Sub(t.window.From).Hours(), t.calls
	}
	if n := len(t.blocked); n > 0 {
		slices.Sort(t.blocked)
		median := (t.blocked[(n-1)/2] + t.blocked[n/2]) / 2
		ms[1].HasValue, ms[1].Value, ms[1].Count = true, median.Seconds(), n
	}
	if t.answers > 0 {
		ms[2].HasValue, ms[2].Value, ms[2].Count = true, float64(t.byAgent)/float64(t.answers), t.answers
		ms[3].HasValue, ms[3].Value, ms[3].Count = true, float64(t.reversed)/float64(t.answers), t.answers
	}
	return ms
}
