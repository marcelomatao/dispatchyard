package measures

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// t0 is when the tests' window starts.
var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// window is the tests' window: the first week of December.
var window = Window{From: t0, To: t0.Add(7 * 24 * time.Hour)}

// logOf appends events to a log in memory.
type logOf struct {
	t     *testing.T
	store *memory.Store
	n     int
	data  string // of the events added next; empty for none
}

func newLog(t *testing.T) *logOf { return &logOf{t: t, store: memory.New()} }

// add appends an event of type typ about subject, by actor, at at, to
// customer c's log.
func (l *logOf) add(c eventlog.CustomerID, typ, subject, actor string, at time.Time) {
	l.t.Helper()
	head, err := l.store.Head(l.t.Context(), c)
	if err != nil {
		l.t.Fatal(err)
	}
	l.n++
	e := eventlog.Event{
		ID: fmt.Sprintf("evt_%d", l.n), Source: "/test", Type: typ, Subject: subject, Time: at,
		DataContentType: "application/json", Data: []byte(cmp.Or(l.data, `{}`)), Customer: c, Actor: actor, SchemaVersion: 1,
	}.Seal(head)
	if err := l.store.Append(l.t.Context(), head, []eventlog.Event{e}); err != nil {
		l.t.Fatal(err)
	}
}

// blocked appends blocker id of c raised at raised and, unless by is
// empty, answered by by after d.
func (l *logOf) blocked(c eventlog.CustomerID, id string, raised time.Time, d time.Duration, by string) {
	l.t.Helper()
	l.add(c, blocker.RaisedType, id, "agent:build-bot", raised)
	if by != "" {
		l.add(c, blocker.AnsweredType, id, by, raised.Add(d))
	}
}

func compute(t *testing.T, l *logOf, c eventlog.CustomerID, w Window) map[string]Measure {
	t.Helper()
	ms, err := Compute(t.Context(), l.store, c, w)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	out := make(map[string]Measure)
	for _, m := range ms {
		keys = append(keys, m.Key)
		out[m.Key] = m
	}
	if !slices.Equal(keys, allKeys) {
		t.Fatalf("measures = %v, want %v in that order", keys, allKeys)
	}
	return out
}

var allKeys = []string{
	CoordinationCalls, BlockedTime, AnsweredWithoutPerson, AnswersReversed,
	SessionsKilledForMemory, QuotaUnused, MachineUseQueued,
}

// Every measure is there, with its name, its direction and the window,
// on an empty log too; none has a value, which is not zero; the ones the
// log has events for count none, and the others name what will feed them.
func TestComputeOnAnEmptyLog(t *testing.T) {
	ms := compute(t, newLog(t), "acme", window)
	wantDir := map[string]Direction{
		CoordinationCalls: Down, BlockedTime: Down, AnsweredWithoutPerson: Up, AnswersReversed: Down,
		SessionsKilledForMemory: Zero, QuotaUnused: Down, MachineUseQueued: Up,
	}
	recorded := []string{CoordinationCalls, BlockedTime, AnsweredWithoutPerson, AnswersReversed}
	for key, m := range ms {
		if m.Name == "" || m.Of == "" || m.Direction != wantDir[key] || m.Window != window {
			t.Errorf("%s = %+v, want a name, what it counts, direction %v and the window", key, m, wantDir[key])
		}
		if m.HasValue || m.Value != 0 || m.Count != 0 {
			t.Errorf("%s has a value on an empty log: %+v", key, m)
		}
		if fed := m.FedBy != ""; fed == slices.Contains(recorded, key) {
			t.Errorf("%s: FedBy = %q; want it set only on a measure with no events yet", key, m.FedBy)
		}
	}
}

// The median blocked time is over the blockers answered in the window,
// from their raising to their answer, whenever they were raised; the share
// answered without a person is over the same answers. Another customer's
// blockers, ones still open and ones answered outside the window are not
// counted.
func TestComputeBlockers(t *testing.T) {
	l := newLog(t)
	h := time.Hour
	l.blocked("acme", "b-before", t0.Add(-2*h), h, "person:ana")            // answered before the window
	l.blocked("acme", "b-across", t0.Add(-h), 3*h, "person:ana")            // 3h, answered in it
	l.blocked("acme", "b1", t0.Add(h), 10*time.Minute, "agent:lead-bot")    // 10m
	l.add("globex", blocker.RaisedType, "g1", "agent:other", t0.Add(h))     // another customer's
	l.blocked("acme", "b2", t0.Add(2*h), 20*time.Minute, "person:bo")       // 20m
	l.blocked("acme", "b-open", t0.Add(3*h), 0, "")                         // never answered
	l.blocked("acme", "b3", t0.Add(4*h), 30*time.Minute, "agent:lead-bot")  // 30m
	l.add("globex", blocker.AnsweredType, "g1", "agent:other", t0.Add(2*h)) // another customer's
	l.add("acme", agentsession.TypeStale, "s1", "broker", t0.Add(5*h))      // carries no reason
	l.blocked("acme", "b-late", window.To.Add(-h), h, "agent:lead-bot")     // answered at To: after it
	l.blocked("acme", "b-edge", window.From.Add(-h), h, "agent:lead-bot")   // answered at From: in it
	l.add("acme", blocker.ReversedType, "b1", "person:ana", t0.Add(6*h))
	l.add("acme", blocker.ReversedType, "b1", "person:bo", t0.Add(7*h))          // the same answer, once
	l.add("acme", blocker.ReversedType, "b-before", "person:ana", t0.Add(6*h))   // answered before the window
	l.add("acme", blocker.ReversedType, "b2", "person:ana", window.To.Add(24*h)) // reversed since

	ms := compute(t, l, "acme", window)
	// 1h (b-edge), 10m, 20m, 30m, 3h: the median is 30m.
	if m := ms[BlockedTime]; !m.HasValue || m.Count != 5 || m.Unit != Seconds || m.Value != (30*time.Minute).Seconds() {
		t.Errorf("blocked time = %+v, want 30m over 5 blockers", m)
	}
	// b1, b3 and b-edge without a person, b-across and b2 by one.
	if m := ms[AnsweredWithoutPerson]; !m.HasValue || m.Count != 5 || m.Unit != Share || m.Value != 0.6 {
		t.Errorf("answered without a person = %+v, want 0.6 over 5 answers", m)
	}
	// b1 and b2.
	if m := ms[AnswersReversed]; !m.HasValue || m.Count != 5 || m.Unit != Share || m.Value != 0.4 {
		t.Errorf("answers reversed = %+v, want 0.4 of 5 answers", m)
	}
	if m := ms[SessionsKilledForMemory]; m.HasValue || m.FedBy == "" {
		t.Errorf("sessions killed for memory = %+v, want no data yet: a stale session gives no reason", m)
	}

	g := compute(t, l, "globex", window)
	if m := g[BlockedTime]; !m.HasValue || m.Count != 1 || m.Value != h.Seconds() {
		t.Errorf("globex's blocked time = %+v, want its one blocker's hour", m)
	}
	if m := g[AnsweredWithoutPerson]; !m.HasValue || m.Count != 1 || m.Value != 1 {
		t.Errorf("globex's answered without a person = %+v, want all of its one", m)
	}
}

// The model calls of the digests judged in the window count, failed ones
// too, over its hours.
func TestComputeCoordinationCalls(t *testing.T) {
	l := newLog(t)
	l.data = `{"calls":[{"model":"small","outcome":"done"},{"model":"top","outcome":"failed"}]}`
	l.add("acme", judgment.JudgedType, "judgment", "broker", t0.Add(-time.Hour))
	l.add("acme", judgment.JudgedType, "judgment", "broker", t0)
	l.data = `{"calls":[{"model":"small","outcome":"done"}]}`
	l.add("acme", judgment.JudgedType, "judgment", "broker", t0.Add(time.Hour))
	l.add("globex", judgment.JudgedType, "judgment", "broker", t0.Add(time.Hour))
	if m := compute(t, l, "acme", window)[CoordinationCalls]; !m.HasValue || m.Count != 3 || m.Unit != PerHour || m.Value != 3.0/(7*24) {
		t.Errorf("coordination calls = %+v, want 3 in a week", m)
	}
	l.data = "no"
	l.add("acme", judgment.JudgedType, "judgment", "broker", t0.Add(2*time.Hour))
	if _, err := Compute(t.Context(), l.store, "acme", window); !errors.Is(err, judgment.ErrMalformed) {
		t.Errorf("a digest that does not read: %v", err)
	}
}

// With an even count, the median is halfway between the middle two; an
// answer that the log puts before its blocker counts as no time blocked.
func TestComputeMedianOfAnEvenCount(t *testing.T) {
	l := newLog(t)
	l.blocked("acme", "b1", t0.Add(time.Hour), 10*time.Minute, "person:ana")
	l.blocked("acme", "b2", t0.Add(time.Hour), 40*time.Minute, "person:ana")
	l.blocked("acme", "b3", t0.Add(time.Hour), -5*time.Minute, "person:ana")
	l.blocked("acme", "b4", t0.Add(time.Hour), time.Hour, "person:ana")
	m := compute(t, l, "acme", window)[BlockedTime]
	if !m.HasValue || m.Count != 4 || m.Value != (25*time.Minute).Seconds() {
		t.Errorf("blocked time = %+v, want 25m over 4", m)
	}
	if m := compute(t, l, "acme", window)[AnsweredWithoutPerson]; !m.HasValue || m.Value != 0 || m.Count != 4 {
		t.Errorf("answered without a person = %+v, want a value of zero: every answer was a person's", m)
	}
}

// Compute reads the whole log, however many reads it takes.
func TestComputeReadsTheWholeLog(t *testing.T) {
	l := newLog(t)
	for i := range readSize + 10 {
		l.blocked("acme", fmt.Sprintf("b%d", i), t0.Add(time.Hour), time.Minute, "agent:lead-bot")
	}
	if m := compute(t, l, "acme", window)[BlockedTime]; m.Count != readSize+10 {
		t.Errorf("blocked time counts %d blockers, want %d", m.Count, readSize+10)
	}
}

type failingLog struct{ *memory.Store }

var errRead = errors.New("disk on fire")

func (failingLog) Read(context.Context, eventlog.CustomerID, uint64, int) ([]eventlog.Event, error) {
	return nil, errRead
}

// A log that cannot be read gives no measures, and says why.
func TestComputeReportsAReadError(t *testing.T) {
	l := newLog(t)
	l.blocked("acme", "b1", t0, time.Minute, "person:ana")
	if _, err := Compute(t.Context(), failingLog{Store: l.store}, "acme", window); !errors.Is(err, errRead) {
		t.Errorf("Compute = %v, want the read error", err)
	}
}

// A measure's basis names one item in the singular and any other count in
// the plural, for every measure.
func TestBasisCountsOneInTheSingular(t *testing.T) {
	for key, m := range compute(t, newLog(t), "acme", window) {
		m.Count = 1
		one := m.Basis()
		m.Count = 2
		two := m.Basis()
		if !strings.HasPrefix(one, "1 ") || one == "1 "+m.Of {
			t.Errorf("%s with one item = %q, want 1 and the singular of %q", key, one, m.Of)
		}
		if two != "2 "+m.Of {
			t.Errorf("%s with two items = %q, want %q", key, two, "2 "+m.Of)
		}
		m.Count = 0
		if zero := m.Basis(); zero != "0 "+m.Of {
			t.Errorf("%s with none = %q, want %q", key, zero, "0 "+m.Of)
		}
	}
}
