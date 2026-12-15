package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// The toy view's event types: set a key to the event's data, delete a key,
// add to a per-subject counter, and one the view refuses.
const (
	typeSet  = "test.kv.set"
	typeDel  = "test.kv.del"
	typeIncr = "test.kv.incr"
	typeBoom = "test.kv.boom"
)

const acme eventlog.CustomerID = "acme"

// kvView is a key/value view with per-subject counters, built only from the
// events it is given.
type kvView struct {
	Values   map[string]string `json:"values"`
	Counters map[string]int64  `json:"counters"`
	Events   uint64            `json:"events"`

	applied int // Apply calls since it was made; not part of the state
}

var _ views.View = (*kvView)(nil)

func newKV() *kvView {
	return &kvView{Values: make(map[string]string), Counters: make(map[string]int64)}
}

func (v *kvView) Apply(e eventlog.Event) error {
	v.applied++
	switch e.Type {
	case typeSet:
		v.Values[e.Subject] = string(e.Data)
	case typeDel:
		delete(v.Values, e.Subject)
	case typeIncr:
		v.Counters[e.Subject] += int64(len(e.Data)) + 1
	default:
		return fmt.Errorf("unknown event type %q", e.Type)
	}
	v.Events++
	return nil
}

func (v *kvView) Snapshot() ([]byte, error) { return json.Marshal(v) }

func (v *kvView) Restore(b []byte) error {
	r := newKV()
	if err := json.Unmarshal(b, r); err != nil {
		return err
	}
	if r.Values == nil || r.Counters == nil {
		return errors.New("snapshot is missing a map")
	}
	*v = *r
	return nil
}

// state is the view's state as comparable text: JSON sorts map keys.
func state(t *testing.T, v *kvView) string {
	t.Helper()
	b, err := v.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return string(b)
}

// replay is the reference: the events applied in order to a fresh view.
func replay(t *testing.T, events []eventlog.Event) string {
	t.Helper()
	v := newKV()
	for _, e := range events {
		if err := v.Apply(e); err != nil {
			t.Fatalf("reference replay of seq %d: %v", e.Seq, err)
		}
	}
	return state(t, v)
}

// runnerState reads a runner's state and anchor together.
func runnerState(t *testing.T, r *views.Runner[*kvView]) (string, eventlog.Anchor) {
	t.Helper()
	var s string
	var a eventlog.Anchor
	r.Read(func(v *kvView, anchor eventlog.Anchor) { s, a = state(t, v), anchor })
	return s, a
}

// event returns an unsealed, valid event of the toy view.
func event(typ, subject, data string) eventlog.Event {
	e := eventlog.Event{
		ID: "id-" + subject, Source: "/views-test", Type: typ, Subject: subject,
		Time: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), DataContentType: "text/plain",
		Customer: acme, Actor: "views-test", SchemaVersion: 1,
	}
	if data != "" {
		e.Data = []byte(data)
	}
	return e
}

// seal chains events after anchor.
func seal(after eventlog.Anchor, events []eventlog.Event) []eventlog.Event {
	out := make([]eventlog.Event, len(events))
	for i, e := range events {
		e.ID = fmt.Sprintf("%s-%d", e.ID, after.Seq+1)
		out[i] = e.Seal(after)
		after = out[i].Anchor()
	}
	return out
}

// randomEvents returns n sealed events after anchor, drawn from rng.
func randomEvents(rng *rand.Rand, after eventlog.Anchor, n int) []eventlog.Event {
	types := []string{typeSet, typeSet, typeDel, typeIncr}
	raw := make([]eventlog.Event, n)
	for i := range raw {
		data := ""
		if rng.IntN(3) > 0 {
			data = fmt.Sprintf("v%d", rng.IntN(1000))
		}
		raw[i] = event(types[rng.IntN(len(types))], fmt.Sprintf("k%d", rng.IntN(8)), data)
	}
	return seal(after, raw)
}

func appendAll(t *testing.T, s eventlog.Store, after eventlog.Anchor, events []eventlog.Event) eventlog.Anchor {
	t.Helper()
	if len(events) == 0 {
		return after
	}
	if err := s.Append(t.Context(), after, events); err != nil {
		t.Fatalf("append %d events after seq %d: %v", len(events), after.Seq, err)
	}
	return events[len(events)-1].Anchor()
}

// tamperStore changes what Read returns from the store under it: the event at
// seq is altered without being resealed, dropped, or given to another customer.
type tamperStore struct {
	eventlog.Store
	seq  uint64
	mode string
}

func (s tamperStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	events, err := s.Store.Read(ctx, c, from, limit)
	if err != nil {
		return nil, err
	}
	out := events[:0]
	for _, e := range events {
		if e.Seq == s.seq {
			switch s.mode {
			case "changed":
				e.Data = []byte("forged")
			case "dropped":
				continue
			case "other customer":
				e.Customer = "globex"
				e = e.Seal(eventlog.Anchor{Seq: e.Seq - 1, Hash: e.PrevHash})
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func TestCatchUpBuildsTheStateOfTheLog(t *testing.T) {
	events := randomEvents(rand.New(rand.NewPCG(1, 2)), eventlog.Anchor{}, 40)
	for _, pageSize := range []int{1, 3, 40, 500} {
		t.Run(fmt.Sprintf("page size %d", pageSize), func(t *testing.T) {
			s := memory.New()
			head := appendAll(t, s, eventlog.Anchor{}, events)
			r := views.New(s, acme, newKV, views.WithPageSize(pageSize))
			if err := r.CatchUp(t.Context()); err != nil {
				t.Fatalf("catch up: %v", err)
			}
			got, anchor := runnerState(t, r)
			if want := replay(t, events); got != want {
				t.Fatalf("state:\n got %s\nwant %s", got, want)
			}
			if anchor != head || r.Anchor() != head {
				t.Fatalf("anchor: got %+v and %+v, want %+v", anchor, r.Anchor(), head)
			}
		})
	}
}

func TestCatchUpOfAnEmptyLog(t *testing.T) {
	r := views.New(memory.New(), acme, newKV)
	if err := r.CatchUp(t.Context()); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if got, anchor := runnerState(t, r); got != state(t, newKV()) || anchor != (eventlog.Anchor{}) {
		t.Fatalf("empty log gave state %s at %+v", got, anchor)
	}
}

func TestCatchUpContinuesFromWhereItStopped(t *testing.T) {
	s := memory.New()
	rng := rand.New(rand.NewPCG(3, 4))
	first := randomEvents(rng, eventlog.Anchor{}, 7)
	head := appendAll(t, s, eventlog.Anchor{}, first)
	r := views.New(s, acme, newKV, views.WithPageSize(2))
	if err := r.CatchUp(t.Context()); err != nil {
		t.Fatalf("first catch up: %v", err)
	}
	second := randomEvents(rng, head, 9)
	head = appendAll(t, s, head, second)
	if err := r.CatchUp(t.Context()); err != nil {
		t.Fatalf("second catch up: %v", err)
	}
	var applied int
	r.Read(func(v *kvView, _ eventlog.Anchor) { applied = v.applied })
	if got, want := applied, len(first)+len(second); got != want {
		t.Fatalf("view applied %d events, want each of the %d once", got, want)
	}
	if got, anchor := runnerState(t, r); got != replay(t, append(first, second...)) || anchor != head {
		t.Fatalf("state after two catch ups is %s at %+v", got, anchor)
	}
}

func TestCatchUpStopsAtABrokenChain(t *testing.T) {
	const pageSize, broken = 4, 10
	events := randomEvents(rand.New(rand.NewPCG(5, 6)), eventlog.Anchor{}, 20)
	for _, mode := range []string{"changed", "dropped", "other customer"} {
		t.Run(mode, func(t *testing.T) {
			s := memory.New()
			appendAll(t, s, eventlog.Anchor{}, events)
			r := views.New(tamperStore{Store: s, seq: broken, mode: mode}, acme, newKV,
				views.WithPageSize(pageSize))
			err := r.CatchUp(t.Context())
			var chainErr *eventlog.ChainError
			if !errors.As(err, &chainErr) {
				t.Fatalf("catch up over a %s event: got %v, want a *eventlog.ChainError", mode, err)
			}
			if chainErr.Seq != broken {
				t.Fatalf("chain error at seq %d, want %d", chainErr.Seq, broken)
			}
			// Nothing of the page holding the broken event is applied.
			got, anchor := runnerState(t, r)
			if want := events[7].Anchor(); anchor != want {
				t.Fatalf("anchor after the break: got seq %d, want %d", anchor.Seq, want.Seq)
			}
			if want := replay(t, events[:8]); got != want {
				t.Fatalf("state after the break:\n got %s\nwant %s", got, want)
			}
			// The runner stays stopped.
			if again := r.CatchUp(t.Context()); !errors.As(again, &chainErr) {
				t.Fatalf("second catch up: got %v, want the chain error again", again)
			}
		})
	}
}

func TestCatchUpStopsAtAnEventTheViewRefuses(t *testing.T) {
	s := memory.New()
	events := seal(eventlog.Anchor{}, []eventlog.Event{
		event(typeSet, "a", "1"), event(typeBoom, "b", ""), event(typeSet, "c", "3"),
	})
	appendAll(t, s, eventlog.Anchor{}, events)
	r := views.New(s, acme, newKV)
	err := r.CatchUp(t.Context())
	if err == nil {
		t.Fatal("catch up over an event the view refuses succeeded")
	}
	if anchor := r.Anchor(); anchor != events[0].Anchor() {
		t.Fatalf("anchor after the refused event: got seq %d, want 1", anchor.Seq)
	}
}

func TestReplayingTwiceGivesTheSameState(t *testing.T) {
	events := randomEvents(rand.New(rand.NewPCG(7, 8)), eventlog.Anchor{}, 60)
	if a, b := replay(t, events), replay(t, events); a != b {
		t.Fatalf("two replays differ:\n%s\n%s", a, b)
	}
	s := memory.New()
	appendAll(t, s, eventlog.Anchor{}, events)
	var states []string
	for range 2 {
		r := views.New(s, acme, newKV, views.WithPageSize(7))
		if err := r.CatchUp(t.Context()); err != nil {
			t.Fatalf("catch up: %v", err)
		}
		got, _ := runnerState(t, r)
		states = append(states, got)
	}
	if states[0] != states[1] || states[0] != replay(t, events) {
		t.Fatalf("two rebuilds differ:\n%s\n%s", states[0], states[1])
	}
}
