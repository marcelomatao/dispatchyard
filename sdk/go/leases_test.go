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

// leaseCase is one case of the shared lease fixtures
// (testdata/clients/leases.json).
type leaseCase struct {
	Name         string    `json:"name"`
	RequestLease leaseCall `json:"request_lease"`
	Step         string    `json:"step"`
	Release      leaseCall `json:"release"`
	StepRuns     bool      `json:"step_runs"`
	Released     string    `json:"released"`
	Result       string    `json:"result"`
	Reason       string    `json:"reason"`
}

// leaseCall is what the fake broker answers a tool with: a result, or a
// refusal with its message.
type leaseCall struct {
	Result map[string]any `json:"result"`
	Error  string         `json:"error"`
}

func readLeaseCases(t *testing.T) []leaseCase {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash("../../testdata/clients/leases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []leaseCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

// serve answers tool on f as call says, recording each call's arguments.
func (call leaseCall) serve(f *fakeBroker, tool string, mu *sync.Mutex, got *[]map[string]any) {
	f.handle(tool, func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		mu.Lock()
		*got = append(*got, args)
		mu.Unlock()
		if call.Error != "" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: call.Error}}}, nil
		}
		return call.Result, nil
	})
}

var errStep = errors.New("the step failed")

// Every case of the shared lease fixtures, through WithLease.
func TestWithLeaseFixtures(t *testing.T) {
	for _, tc := range readLeaseCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			f := newFakeBroker(t)
			var mu sync.Mutex
			var requests, releases []map[string]any
			tc.RequestLease.serve(f, "request_lease", &mu, &requests)
			tc.Release.serve(f, "release", &mu, &releases)
			c, _ := connectFake(t, f, time.Now())
			ran := false
			var err error
			func() {
				defer func() {
					if p := recover(); p != nil {
						err = p.(error)
					}
				}()
				err = c.WithLease(t.Context(), RequestLeaseInput{SessionID: "ses_1", Kind: "test", Repo: "r", Command: "make check"},
					func(context.Context, Lease) error {
						ran = true
						switch tc.Step {
						case "fails":
							return errStep
						case "throws":
							panic(errStep)
						}
						return nil
					})
			}()
			if ran != tc.StepRuns {
				t.Errorf("the step ran: %v, want %v", ran, tc.StepRuns)
			}
			if len(requests) != 1 || requests[0]["kind"] != "test" || requests[0]["session_id"] != "ses_1" {
				t.Errorf("request_lease calls: %v, want one for the step", requests)
			}
			switch {
			case tc.Released == "" && len(releases) != 0:
				t.Errorf("release calls: %v, want none", releases)
			case tc.Released != "" && (len(releases) != 1 || releases[0]["lease_id"] != tc.Released):
				t.Errorf("release calls: %v, want one for %s", releases, tc.Released)
			}
			var tool *ToolError
			var queued *QueuedError
			switch tc.Result {
			case "ok":
				if err != nil {
					t.Errorf("err = %v, want none", err)
				}
			case "step_error":
				if !errors.Is(err, errStep) || err.Error() != errStep.Error() {
					t.Errorf("err = %v, want the step's own error", err)
				}
			case "queued":
				if !errors.As(err, &queued) || queued.Lease.Reason != tc.Reason {
					t.Errorf("err = %v, want queued for %q", err, tc.Reason)
				}
			case "request_error", "release_error":
				want := map[string]string{"request_error": "request_lease", "release_error": "release"}[tc.Result]
				if !errors.As(err, &tool) || tool.Tool != want {
					t.Errorf("err = %v, want %s's refusal", err, want)
				}
			default:
				t.Fatalf("unknown result %q", tc.Result)
			}
		})
	}
}

// The release is sent even when the step's context has ended.
func TestWithLeaseReleasesAfterTheContextEnds(t *testing.T) {
	f := newFakeBroker(t)
	var mu sync.Mutex
	var requests, releases []map[string]any
	leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "granted"}}.serve(f, "request_lease", &mu, &requests)
	leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "released"}}.serve(f, "release", &mu, &releases)
	c, _ := connectFake(t, f, time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	err := c.WithLease(ctx, RequestLeaseInput{SessionID: "ses_1", Kind: "test", Repo: "r", Command: "c"},
		func(ctx context.Context, _ Lease) error {
			cancel()
			return ctx.Err()
		})
	if !errors.Is(err, context.Canceled) || len(releases) != 1 {
		t.Errorf("err = %v, releases %v; want the step's error and one release", err, releases)
	}
}

// RequestLease asks for version 3's output, and gives the step its lease's
// start token.
func TestWithLeaseGivesTheStepItsStartToken(t *testing.T) {
	f := newFakeBroker(t)
	var mu sync.Mutex
	var requests, releases []map[string]any
	leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "granted", "start_token": "lst_ABC"}}.serve(f, "request_lease", &mu, &requests)
	leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "released"}}.serve(f, "release", &mu, &releases)
	c, _ := connectFake(t, f, time.Now())
	var got Lease
	err := c.WithLease(t.Context(), RequestLeaseInput{SessionID: "ses_1", Kind: "test", Repo: "r", Command: "c"},
		func(_ context.Context, l Lease) error { got = l; return nil })
	if err != nil || got.StartToken != "lst_ABC" {
		t.Fatalf("the step got %+v, %v; want start token lst_ABC", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 || requests[0]["output_version"] != "v3" {
		t.Errorf("requests %v, want one asking for output v3", requests)
	}
}
