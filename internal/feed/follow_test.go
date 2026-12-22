package feed

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// appendTo appends one event of each type to customer's log, in order.
func appendTo(t *testing.T, store eventlog.Store, customer eventlog.CustomerID, types ...string) {
	t.Helper()
	for _, typ := range types {
		e := sessionEvent(t, typ, map[string]any{"session_id": "s1"})
		e.ID, e.Customer, e.Seq = typ+"-"+string(customer), customer, 0
		head, err := store.Head(t.Context(), customer)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
			t.Fatal(err)
		}
	}
}

// testLimits are small limits, with a wait long enough that a test ends
// by an event or a cancel, not by the wait running out.
var testLimits = Limits{Page: 2, MaxEvents: 100, MaxScan: 1000, Wait: time.Minute}

// sent is one event Follow sent.
type sent struct {
	kind string
	seq  uint64
	c    eventlog.CustomerID
}

// follow runs Follow and returns what it sent and the position it
// returned.
func follow(ctx context.Context, store eventlog.Store, c eventlog.CustomerID, pos uint64, kinds []string,
	lim Limits,
) ([]sent, uint64, error) {
	var got []sent
	pos, err := Follow(ctx, store, c, pos, kinds, lim, func(_ context.Context, kind string, e eventlog.Event) error {
		got = append(got, sent{kind: kind, seq: e.Seq, c: e.Customer})
		return nil
	})
	return got, pos, err
}

func seqs(ss []sent) []uint64 {
	var out []uint64
	for _, s := range ss {
		out = append(out, s.seq)
	}
	return out
}

// mixedLog is acme's log: agent, agent, blocker, agent, blocker, with one
// event of globex's beside it.
func mixedLog(t *testing.T) eventlog.Store {
	t.Helper()
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat, blocker.RaisedType,
		agentsession.TypeStale, blocker.RaisedType)
	appendTo(t, store, "globex", blocker.RaisedType)
	return store
}

func TestFollowSendsOnlyTheKindsAskedFor(t *testing.T) {
	store := mixedLog(t)
	for name, c := range map[string]struct {
		kinds []string
		want  []uint64
	}{
		"agent":             {[]string{"agent"}, []uint64{1, 2, 4}},
		"blocker":           {[]string{"blocker"}, []uint64{3, 5}},
		"agent and blocker": {[]string{"agent", "blocker"}, []uint64{1, 2, 3, 4, 5}},
	} {
		t.Run(name, func(t *testing.T) {
			got, pos, err := follow(t.Context(), store, "acme", 0, c.kinds, testLimits)
			if err != nil || pos != 5 || !slices.Equal(seqs(got), c.want) {
				t.Errorf("sent %v, returned %d, %v; want %v and 5", seqs(got), pos, err, c.want)
			}
			for _, s := range got {
				if s.c != "acme" || KindOf(typeAt(t, store, s.seq)) != s.kind {
					t.Errorf("sent %+v", s)
				}
			}
		})
	}
}

// typeAt returns the type of acme's event at seq.
func typeAt(t *testing.T, store eventlog.Store, seq uint64) string {
	t.Helper()
	es, err := store.Read(t.Context(), "acme", seq, 1)
	if err != nil || len(es) != 1 {
		t.Fatalf("read acme %d: %v, %v", seq, es, err)
	}
	return es[0].Type
}

func TestFollowStopsAtItsLimits(t *testing.T) {
	store := mixedLog(t)
	got, pos, err := follow(t.Context(), store, "acme", 0, []string{"blocker"},
		Limits{Page: 2, MaxEvents: 100, MaxScan: 3, Wait: time.Minute})
	if err != nil || pos != 3 || !slices.Equal(seqs(got), []uint64{3}) {
		t.Errorf("MaxScan 3: sent %v, returned %d, %v; want the blocker at 3", seqs(got), pos, err)
	}
	got, pos, err = follow(t.Context(), store, "acme", 0, []string{"agent"},
		Limits{Page: 2, MaxEvents: 2, MaxScan: 1000, Wait: time.Minute})
	if err != nil || pos != 2 || !slices.Equal(seqs(got), []uint64{1, 2}) {
		t.Errorf("MaxEvents 2: sent %v, returned %d, %v; want 1 and 2", seqs(got), pos, err)
	}
}

// With nothing to send, Follow waits for the next event of the customer.
func TestFollowWaitsForTheNextEvent(t *testing.T) {
	store := mixedLog(t)
	type result struct {
		got []sent
		pos uint64
		err error
	}
	done := make(chan result, 1)
	go func() {
		got, pos, err := follow(t.Context(), store, "acme", 5, []string{"blocker"}, testLimits)
		done <- result{got, pos, err}
	}()
	appendTo(t, store, "acme", agentsession.TypeHeartbeat, blocker.RaisedType)
	r := <-done
	if r.err != nil || !slices.Equal(seqs(r.got), []uint64{7}) || r.pos != 7 {
		t.Errorf("sent %v, returned %d, %v; want the blocker at 7", seqs(r.got), r.pos, r.err)
	}
}

// When its wait runs out, Follow returns the position it read up to.
func TestFollowReturnsWhenItsWaitRunsOut(t *testing.T) {
	store := mixedLog(t)
	got, pos, err := follow(t.Context(), store, "acme", 0, []string{"answer"},
		Limits{Page: 2, MaxEvents: 100, MaxScan: 1000, Wait: time.Millisecond})
	if err != nil || pos != 5 || len(got) != 0 {
		t.Errorf("sent %v, returned %d, %v; want nothing, read up to 5", seqs(got), pos, err)
	}
}

func TestFollowEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := follow(ctx, mixedLog(t), "acme", 5, []string{"agent"}, testLimits); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestFollowStopsWhenASendFails(t *testing.T) {
	boom := errors.New("boom")
	sends := 0
	_, err := Follow(t.Context(), mixedLog(t), "acme", 0, []string{"agent"}, testLimits,
		func(context.Context, string, eventlog.Event) error {
			sends++
			return boom
		})
	if !errors.Is(err, boom) || sends != 1 {
		t.Errorf("err %v after %d sends, want boom after 1", err, sends)
	}
}

// liarStore answers every read with an event of another customer.
type liarStore struct{ eventlog.Store }

func (liarStore) Read(context.Context, eventlog.CustomerID, uint64, int) ([]eventlog.Event, error) {
	return []eventlog.Event{{Customer: "globex", Seq: 1, Type: agentsession.TypeRegistered}}, nil
}

// An event of another customer, or out of order, from the store stops
// Follow with an error, unsent.
func TestFollowStopsOnAnEventItDidNotAskFor(t *testing.T) {
	got, _, err := follow(t.Context(), liarStore{memory.New()}, "acme", 0, []string{"agent"}, testLimits)
	var r *Refusal
	if err == nil || errors.As(err, &r) || len(got) != 0 {
		t.Errorf("sent %v, err %v; want the broker's failure and nothing sent", got, err)
	}
}

func TestStart(t *testing.T) {
	store := mixedLog(t)
	two := uint64(2)
	for name, c := range map[string]struct {
		c     eventlog.CustomerID
		after *uint64
		want  uint64
	}{
		"the head by default":   {"acme", nil, 5},
		"after a position":      {"acme", &two, 2},
		"an empty log's head":   {"initech", nil, 0},
		"another customer head": {"globex", nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := Start(t.Context(), store, c.c, c.after); err != nil || got != c.want {
				t.Errorf("Start = %d, %v; want %d", got, err, c.want)
			}
		})
	}
	_, err := Start(t.Context(), store, "globex", &two)
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), "position 2 is past the end of this customer's log, at 1") {
		t.Errorf("Start past the head = %v, want a refusal", err)
	}
}

// FollowAll sends every event of the customer's log, those of no kind
// with the kind "", and keeps Follow's limits.
func TestFollowAllSendsEveryEvent(t *testing.T) {
	store := mixedLog(t)
	appendTo(t, store, "acme", "dev.dispatchyard.customer.opened")
	var got []sent
	pos, err := FollowAll(t.Context(), store, "acme", 1, testLimits, func(_ context.Context, kind string, e eventlog.Event) error {
		got = append(got, sent{kind: kind, seq: e.Seq, c: e.Customer})
		return nil
	})
	if err != nil || pos != 6 || !slices.Equal(seqs(got), []uint64{2, 3, 4, 5, 6}) {
		t.Fatalf("sent %v, returned %d, %v; want 2 to 6", seqs(got), pos, err)
	}
	for _, s := range got {
		if s.c != "acme" || s.kind != KindOf(typeAt(t, store, s.seq)) {
			t.Errorf("sent %+v", s)
		}
	}
	if got[4].kind != "" {
		t.Errorf("the event of no kind was sent as %q", got[4].kind)
	}
	got = nil
	pos, err = FollowAll(t.Context(), store, "acme", 0, Limits{Page: 2, MaxEvents: 2, MaxScan: 1000, Wait: time.Minute},
		func(_ context.Context, kind string, e eventlog.Event) error {
			got = append(got, sent{kind: kind, seq: e.Seq, c: e.Customer})
			return nil
		})
	if err != nil || pos != 2 || !slices.Equal(seqs(got), []uint64{1, 2}) {
		t.Errorf("MaxEvents 2: sent %v, returned %d, %v; want 1 and 2", seqs(got), pos, err)
	}
}
