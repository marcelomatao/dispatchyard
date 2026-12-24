package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// waitCase is one of the shared fixtures' wait_cases
// (testdata/clients/leases.json).
type waitCase struct {
	leaseCase
	WaitMS int     `json:"wait_ms"`
	Events []Event `json:"events"`
}

func readWaitCases(t *testing.T) []waitCase {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash("../../testdata/clients/leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []waitCase `json:"wait_cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("the fixtures have no wait_cases")
	}
	return f.Cases
}

// waitBroker is the fixtures' fake broker for wait_cases: a log of events
// that heartbeat and request_lease add to, and subscribe reads.
type waitBroker struct {
	*fakeBroker
	mu       sync.Mutex
	log      []Event
	releases []string
	requests int
}

func (b *waitBroker) add(events ...Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range events {
		e.Position = uint64(len(b.log) + 1)
		e.ID, e.Time, e.Actor = "ev_"+e.Type, "2026-12-23T10:00:00Z", "broker"
		b.log = append(b.log, e)
	}
}

func newWaitBroker(t *testing.T, tc waitCase) *waitBroker {
	t.Helper()
	b := &waitBroker{fakeBroker: newFakeBroker(t)}
	b.handle("heartbeat", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		in := args[HeartbeatInput](b.t, req)
		b.add(Event{Kind: KindAgent, Type: "dev.dispatchyard.agent.heartbeat", Subject: in.SessionID,
			Data: json.RawMessage(`{}`)})
		return map[string]any{"session_id": in.SessionID, "stale_at": "2026-12-23T10:01:00Z"}, nil
	})
	b.handle("request_lease", func(context.Context, *mcp.CallToolRequest) (any, error) {
		b.mu.Lock()
		b.requests++
		b.mu.Unlock()
		b.add(tc.Events...)
		return tc.RequestLease.Result, nil
	})
	b.handle("release", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		in := args[ReleaseInput](b.t, req)
		b.mu.Lock()
		b.releases = append(b.releases, in.LeaseID)
		b.mu.Unlock()
		if tc.Release.Error != "" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: tc.Release.Error}}}, nil
		}
		return tc.Release.Result, nil
	})
	b.handle("subscribe", func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
		in := args[struct {
			Kinds []EventKind `json:"kinds"`
		}](b.t, req)
		b.mu.Lock()
		events := append([]Event(nil), b.log...)
		b.mu.Unlock()
		pos := uint64(len(events))
		if f, ok := req.Params.Meta[metaAfter].(float64); ok {
			pos = uint64(f)
		}
		for _, e := range events {
			if e.Position <= pos {
				continue
			}
			pos = e.Position
			for _, k := range in.Kinds {
				if e.Kind != k {
					continue
				}
				e.SubscriptionID = "sub_test"
				msg, err := json.Marshal(e)
				if err != nil {
					return nil, err
				}
				if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: req.Params.GetProgressToken(), Progress: float64(e.Position), Message: string(msg),
				}); err != nil {
					return nil, err
				}
			}
		}
		return &mcp.CallToolResult{Meta: mcp.Meta{metaPosition: pos},
			StructuredContent: map[string]any{"subscription_id": "sub_test"}}, nil
	})
	return b
}

// Every wait case of the shared lease fixtures, through WithLease.
func TestWithLeaseWaitFixtures(t *testing.T) {
	for _, tc := range readWaitCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			b := newWaitBroker(t, tc)
			c, _ := connectFake(t, b.fakeBroker, time.Now())
			ran, token := false, ""
			err := c.WithLease(t.Context(), RequestLeaseInput{SessionID: "ses_1", Kind: "test", Repo: "r",
				Command: "make check", Wait: time.Duration(tc.WaitMS) * time.Millisecond},
				func(_ context.Context, l Lease) error { ran, token = true, l.StartToken; return nil })
			if ran != tc.StepRuns {
				t.Errorf("the step ran: %v, want %v", ran, tc.StepRuns)
			}
			if want, _ := tc.RequestLease.Result["start_token"].(string); ran && token != want {
				t.Errorf("the step's start token: %q, want %q", token, want)
			}
			b.mu.Lock()
			releases, requests := b.releases, b.requests
			b.mu.Unlock()
			if requests != 1 {
				t.Errorf("request_lease calls: %d, want 1", requests)
			}
			switch {
			case tc.Released == "" && len(releases) != 0:
				t.Errorf("release calls: %v, want none", releases)
			case tc.Released != "" && (len(releases) != 1 || releases[0] != tc.Released):
				t.Errorf("release calls: %v, want one for %s", releases, tc.Released)
			}
			var queued *QueuedError
			switch tc.Result {
			case "ok":
				if err != nil {
					t.Errorf("err = %v, want none", err)
				}
			case "queued":
				if !errors.As(err, &queued) || queued.Lease.Reason != tc.Reason {
					t.Errorf("err = %v, want queued for %q", err, tc.Reason)
				}
			default:
				t.Fatalf("unknown result %q", tc.Result)
			}
		})
	}
}

// A broker that refuses heartbeats, or a subscription that ends at once,
// gives no sign that the subscription started: a queued lease is given up
// at once, as with no wait, and not held for the whole wait.
func TestWithLeaseGivesUpWhenItCannotWatch(t *testing.T) {
	tc := waitCase{leaseCase: leaseCase{
		RequestLease: leaseCall{Result: map[string]any{"lease_id": "lse_q", "state": "queued", "reason": "busy"}},
		Release:      leaseCall{Result: map[string]any{"lease_id": "lse_q", "state": "released"}},
	}}
	b := newWaitBroker(t, tc)
	b.handle("heartbeat", func(context.Context, *mcp.CallToolRequest) (any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "no such session"}}}, nil
	})
	c, _ := connectFake(t, b.fakeBroker, time.Now())
	start := time.Now()
	err := c.WithLease(t.Context(), RequestLeaseInput{SessionID: "ses_1", Kind: "test", Repo: "r", Command: "c",
		Wait: time.Minute}, func(context.Context, Lease) error {
		t.Error("the step ran under a queued lease")
		return nil
	})
	var queued *QueuedError
	if !errors.As(err, &queued) || queued.Lease.ID != "lse_q" {
		t.Errorf("err = %v, want lse_q queued", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("it took %v, want it given up at once", d)
	}
	if len(b.releases) != 1 {
		t.Errorf("release calls: %v, want one", b.releases)
	}
}
