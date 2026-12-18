package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// logBroker serves subscribe from a log of events, as the broker does:
// after the position in _meta, at most perCall events of the kinds asked
// for, then the position read up to. Its hooks let a test change what a
// call sends.
type logBroker struct {
	*fakeBroker
	events  []Event // positions 1..n, in order
	perCall int

	mu     sync.Mutex
	afters []any // the _meta after of each call, nil when it had none
	tokens []any // the progress token of each call
	// before runs at the start of call n (from 0), with the events the
	// call would send; it may change what is sent and what the result
	// says, or end the call with an error.
	before func(ctx context.Context, n int, sent []Event, pos *uint64) ([]Event, error)
	// hold runs on call n after its events are sent, before its result.
	hold func(ctx context.Context, n int)
	// skew is added to each notification's progress.
	skew float64
}

func newLogBroker(t *testing.T, kinds string, perCall int) *logBroker {
	t.Helper()
	b := &logBroker{fakeBroker: newFakeBroker(t), perCall: perCall}
	for i, k := range kinds {
		kind := map[rune]EventKind{'a': KindAgent, 'b': KindBlocker, 'n': KindAnswer}[k]
		b.events = append(b.events, Event{
			Position: uint64(i + 1), Kind: kind, Type: "dev.dispatchyard." + string(kind) + ".test",
			ID: "ev_" + string(rune('A'+i)), Time: "2026-12-18T10:00:00Z", Actor: "test",
			Data: json.RawMessage(`{"n":` + string(rune('0'+i%10)) + `}`),
		})
	}
	b.handle("subscribe", b.serve)
	return b
}

func (b *logBroker) serve(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
	in := args[struct {
		Kinds []EventKind `json:"kinds"`
	}](b.t, req)
	after := req.Params.Meta[metaAfter]
	b.mu.Lock()
	n := len(b.afters)
	b.afters = append(b.afters, after)
	b.tokens = append(b.tokens, req.Params.GetProgressToken())
	b.mu.Unlock()
	pos := uint64(0)
	if f, ok := after.(float64); ok {
		pos = uint64(f)
	}
	var sent []Event
	for _, e := range b.events {
		if e.Position <= pos {
			continue
		}
		pos = e.Position
		if slices.Contains(in.Kinds, e.Kind) {
			sent = append(sent, e)
			if len(sent) == b.perCall {
				break
			}
		}
	}
	if b.before != nil {
		var err error
		if sent, err = b.before(ctx, n, sent, &pos); err != nil {
			return nil, err
		}
	}
	for _, e := range sent {
		e.SubscriptionID = "sub_test"
		msg, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: req.Params.GetProgressToken(), Progress: float64(e.Position) + b.skew, Message: string(msg),
		}); err != nil {
			return nil, err
		}
	}
	if b.hold != nil {
		b.hold(ctx, n)
	}
	return &mcp.CallToolResult{
		Meta:              mcp.Meta{metaPosition: pos},
		StructuredContent: map[string]any{"subscription_id": "sub_test"},
	}, nil
}

func (b *logBroker) calls() ([]any, []any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.afters), slices.Clone(b.tokens)
}

var errEnough = errors.New("enough")

// collect subscribes to kinds after after until it has want events, and
// returns their positions.
func collect(t *testing.T, c *Client, kinds []EventKind, after *uint64, want int) ([]uint64, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var got []uint64
	err := c.Subscribe(ctx, SubscribeInput{Kinds: kinds, After: after}, func(e Event) error {
		if e.SubscriptionID != "sub_test" || e.ID == "" || len(e.Data) == 0 {
			t.Errorf("event %+v is not as sent", e)
		}
		got = append(got, e.Position)
		if len(got) == want {
			return errEnough
		}
		return nil
	})
	return got, err
}

func TestSubscribeDeliversInOrderAndResumesFromEachResult(t *testing.T) {
	b := newLogBroker(t, "abnbbanab", 2)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	got, err := collect(t, c, []EventKind{KindBlocker, KindAnswer}, nil, 6)
	if !errors.Is(err, errEnough) {
		t.Fatalf("Subscribe = %v, want the callback's error", err)
	}
	if want := []uint64{2, 3, 4, 5, 7, 9}; !slices.Equal(got, want) {
		t.Errorf("positions %v, want %v", got, want)
	}
	afters, tokens := b.calls()
	// Each call resumes at the position the last one read up to, past
	// the agent event at 6 that was not asked for. Notifications handled
	// after their call's result may let one more call start.
	if want := []any{nil, 3.0, 5.0}; len(afters) < 3 || !slices.Equal(afters[:3], want) {
		t.Errorf("calls resumed after %v, want %v", afters, want)
	}
	for _, tok := range tokens {
		if tok == nil || tok != tokens[0] {
			t.Errorf("progress tokens %v, want one token on one connection", tokens)
		}
	}
}

func TestSubscribeStartsAfterAGivenPosition(t *testing.T) {
	b := newLogBroker(t, "bbbbb", 10)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	after := uint64(3)
	got, err := collect(t, c, []EventKind{KindBlocker}, &after, 2)
	if !errors.Is(err, errEnough) || !slices.Equal(got, []uint64{4, 5}) {
		t.Fatalf("Subscribe = %v, %v; want 4 and 5", got, err)
	}
	if afters, _ := b.calls(); afters[0] != 3.0 {
		t.Errorf("first call resumed after %v, want 3", afters[0])
	}
}

func TestSubscribeResumesAfterTheLastEventDeliveredWhenTheConnectionDrops(t *testing.T) {
	b := newLogBroker(t, "bbbbbb", 10)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	seen := make(chan uint64, 10)
	// The first call sends two events and, once the agent has them, loses
	// the connection before its result.
	b.before = func(_ context.Context, n int, sent []Event, _ *uint64) ([]Event, error) {
		if n != 0 {
			return sent, nil
		}
		return sent[:2], nil
	}
	b.hold = func(ctx context.Context, n int) {
		if n != 0 {
			return
		}
		for p := range seen {
			if p == 2 {
				b.dropAll()
				break
			}
		}
		<-ctx.Done()
	}
	var mu sync.Mutex
	var got []uint64
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := c.Subscribe(ctx, SubscribeInput{Kinds: []EventKind{KindBlocker}}, func(e Event) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e.Position)
		if e.Position <= 2 {
			seen <- e.Position
		}
		if len(got) == 6 {
			return errEnough
		}
		return nil
	})
	if !errors.Is(err, errEnough) || !slices.Equal(got, []uint64{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("Subscribe = %v, %v; want 1 to 6 once each", got, err)
	}
	afters, tokens := b.calls()
	if len(afters) < 2 || afters[1] != 2.0 {
		t.Errorf("calls resumed after %v, want the second after 2", afters)
	}
	if len(tokens) >= 2 && tokens[0] == tokens[1] {
		t.Errorf("the call on the new connection reused progress token %v", tokens[0])
	}
}

func TestSubscribeDropsEventsItHasSeen(t *testing.T) {
	b := newLogBroker(t, "bbbbb", 2)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	b.before = func(_ context.Context, n int, sent []Event, _ *uint64) ([]Event, error) {
		if n == 0 || len(sent) == 0 {
			return sent, nil
		}
		// Send everything from the start again, and the last twice.
		return append(slices.Clone(b.events), sent[len(sent)-1]), nil
	}
	got, err := collect(t, c, []EventKind{KindBlocker}, nil, 5)
	if !errors.Is(err, errEnough) || !slices.Equal(got, []uint64{1, 2, 3, 4, 5}) {
		t.Fatalf("Subscribe = %v, %v; want 1 to 5 once each", got, err)
	}
}

func TestSubscribeDropsKindsItDidNotAskFor(t *testing.T) {
	b := newLogBroker(t, "abab", 10)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	b.before = func(_ context.Context, _ int, _ []Event, _ *uint64) ([]Event, error) {
		return b.events, nil
	}
	got, err := collect(t, c, []EventKind{KindBlocker}, nil, 2)
	if !errors.Is(err, errEnough) || !slices.Equal(got, []uint64{2, 4}) {
		t.Fatalf("Subscribe = %v, %v; want 2 and 4", got, err)
	}
}

func TestSubscribePacesEmptyCalls(t *testing.T) {
	b := newLogBroker(t, "", 10)
	c, waits := connectFake(t, b.fakeBroker, time.Now())
	b.before = func(_ context.Context, n int, sent []Event, _ *uint64) ([]Event, error) {
		if n == 3 {
			return nil, errors.New("stop here")
		}
		return sent, nil
	}
	_, err := collect(t, c, []EventKind{KindBlocker}, nil, 1)
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != "subscribe" {
		t.Fatalf("Subscribe = %v, want the broker's refusal as a *ToolError", err)
	}
	if want := []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond}; !slices.Equal(*waits, want) {
		t.Errorf("waits %v, want %v", *waits, want)
	}
}

func TestSubscribeRefusesWhatIsNotInTheSchema(t *testing.T) {
	cases := map[string]func(n int, sent []Event, pos *uint64) []Event{
		"a position past 2^53": func(_ int, sent []Event, pos *uint64) []Event {
			*pos = 1<<53 + 2
			return sent
		},
		"a position before the last one": func(n int, sent []Event, pos *uint64) []Event {
			if n == 1 {
				*pos = 1
			}
			return sent
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			b := newLogBroker(t, "bbbbb", 2)
			c, _ := connectFake(t, b.fakeBroker, time.Now())
			b.before = func(_ context.Context, n int, sent []Event, pos *uint64) ([]Event, error) {
				return change(n, sent, pos), nil
			}
			if _, err := collect(t, c, []EventKind{KindBlocker}, nil, 5); !errors.Is(err, ErrProtocol) {
				t.Errorf("Subscribe = %v, want ErrProtocol", err)
			}
		})
	}
	t.Run("an event whose position is not its progress", func(t *testing.T) {
		b := newLogBroker(t, "bbbbb", 2)
		b.skew = 1
		c, _ := connectFake(t, b.fakeBroker, time.Now())
		if got, err := collect(t, c, []EventKind{KindBlocker}, nil, 5); !errors.Is(err, ErrProtocol) || len(got) != 0 {
			t.Errorf("Subscribe = %v, %v; want ErrProtocol and no event", got, err)
		}
	})
	t.Run("a result with no position", func(t *testing.T) {
		b := newFakeBroker(t)
		b.handle("subscribe", func(context.Context, *mcp.CallToolRequest) (any, error) {
			return map[string]any{"subscription_id": "sub_test"}, nil
		})
		c, _ := connectFake(t, b, time.Now())
		if _, err := collect(t, c, []EventKind{KindBlocker}, nil, 1); !errors.Is(err, ErrProtocol) {
			t.Errorf("Subscribe = %v, want ErrProtocol", err)
		}
	})
}

func TestSubscribeStopsWhenItsContextEnds(t *testing.T) {
	b := newLogBroker(t, "", 10)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	b.before = func(ctx context.Context, _ int, _ []Event, _ *uint64) ([]Event, error) {
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	err := c.Subscribe(ctx, SubscribeInput{Kinds: []EventKind{KindAgent}}, func(Event) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Subscribe = %v, want context.Canceled", err)
	}
}

func TestSubscribeNeedsKindsAndACallback(t *testing.T) {
	b := newLogBroker(t, "", 10)
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	if err := c.Subscribe(t.Context(), SubscribeInput{}, func(Event) error { return nil }); err == nil {
		t.Error("Subscribe with no kinds worked")
	}
	if err := c.Subscribe(t.Context(), SubscribeInput{Kinds: []EventKind{KindAgent}}, nil); err == nil {
		t.Error("Subscribe with no callback worked")
	}
}
