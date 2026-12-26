package mcptransport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
)

// fakeStepper runs lse_ok's step, streaming it, and gives the error
// named by any other id; lse_cut streams a start and then fails.
type fakeStepper struct {
	got  lease.Holder
	step steprun.Step
}

func (f *fakeStepper) Run(_ context.Context, h lease.Holder, id string, step steprun.Step, send func(*runnerv1.RunEvent) error) error {
	f.got, f.step = h, step
	started := &runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: "dy-x.scope"}}}
	switch id {
	case "lse_ok":
		for _, e := range []*runnerv1.RunEvent{started,
			{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Stream: runnerv1.Stream_STREAM_STDERR, Data: []byte("oops")}}},
			{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: 3}}},
		} {
			if err := send(e); err != nil {
				return err
			}
		}
		return nil
	case "lse_cut":
		_ = send(started)
		return fmt.Errorf("%w ssh: connection lost to 10.0.0.5", steprun.ErrRunner)
	case "lse_other":
		return lease.ErrNoLease
	case "lse_local":
		return fmt.Errorf("%w: machine builder-9", steprun.ErrNoRunner)
	case "lse_started":
		return fmt.Errorf("%w: lease lse_started is running, not granted", lease.ErrMove)
	case "lse_unsigned":
		return fmt.Errorf("%w ssh: %w", steprun.ErrRunner, status.Error(codes.PermissionDenied, "no key of 10.0.0.5"))
	case "lse_elsewhere":
		return &steprun.OtherMachineError{Machine: "builder-1"}
	case "lse_down":
		return fmt.Errorf("%w ssh: dial 10.0.0.5:22: refused", steprun.ErrRunner)
	}
	return errors.New("broken store at secret-path")
}

func runOnSocket(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 7} //nolint:gosec // a uid fits in 32 bits
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), peerKey{}, me), http.MethodPost,
		"http://localhost"+LeaseRunPath, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The socket's owner sends a step and gets its run back, a line a
// event; every refusal says why, and echoes nothing of the runner's.
func TestLeaseRunOnTheSocket(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	stepper := &fakeStepper{}
	h := NewSocketServer(s, SocketOptions{Stepper: stepper}).Handler
	rec := runOnSocket(t, h, `{"lease_id":"lse_ok","argv":["make","check"],"machine":"builder-1","signed_at":1766566800000000001,"signature":"c2ln"}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	var lines []RunLine
	sc := bufio.NewScanner(rec.Body)
	for sc.Scan() {
		var l RunLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 3 || lines[0].Started.Unit != "dy-x.scope" || lines[1].Output.Stream != "stderr" ||
		string(lines[1].Output.Data) != "oops" || lines[2].Exited.Code != 3 {
		t.Errorf("lines %+v", lines)
	}
	if s := stepper.step; stepper.got.Agent != LocalAgent || strings.Join(s.Argv, " ") != "make check" || s.Machine != "builder-1" ||
		s.Signature.At.UnixNano() != 1766566800000000001 || string(s.Signature.Sig) != "sig" {
		t.Errorf("ran %+v for %+v", s, stepper.got)
	}
	if rec := runOnSocket(t, h, `{"lease_id":"lse_unsigned","argv":["make"]}`); rec.Code != http.StatusServiceUnavailable ||
		!strings.Contains(rec.Body.String(), "--step-key") || strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Errorf("a step the runner refused as not signed: %d %s", rec.Code, rec.Body)
	}
	if s := stepper.step; len(s.Signature.Sig) != 0 || !s.Signature.At.IsZero() {
		t.Errorf("a step sent unsigned has a signature: %+v", s)
	}
	rec = runOnSocket(t, h, `{"lease_id":"lse_cut","argv":["make"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"error":"the runner did not say how the step ended`) ||
		strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Errorf("a run cut short: %d %s", rec.Code, rec.Body)
	}
	rec = runOnSocket(t, h, `{"lease_id":"lse_elsewhere","argv":["make"],"machine":"builder-2","signed_at":1,"signature":"c2ln"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(MachineHeader) != "builder-1" {
		t.Errorf("a step signed for another machine: %d, %q", rec.Code, rec.Header().Get(MachineHeader))
	}
	for body, code := range map[string]int{
		`{"lease_id":"lse_other","argv":["make"]}`:   http.StatusNotFound,
		`{"lease_id":"lse_local","argv":["make"]}`:   http.StatusConflict,
		`{"lease_id":"lse_started","argv":["make"]}`: http.StatusConflict,
		`{"lease_id":"lse_down","argv":["make"]}`:    http.StatusServiceUnavailable,
		`{"lease_id":"lse_broken","argv":["make"]}`:  http.StatusInternalServerError,
		`{"lease_id":"lse_ok","argv":[]}`:            http.StatusBadRequest,
		`{"lease_id":"lse_ok","argv":[""]}`:          http.StatusBadRequest,
		`{"lease_id":"a b","argv":["make"]}`:         http.StatusBadRequest,
	} {
		rec := runOnSocket(t, h, body)
		if rec.Code != code || strings.Contains(rec.Body.String(), "secret-path") || strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("%s: %d %q, want %d and nothing from the error", body, rec.Code, rec.Body, code)
		}
	}
}

// A machine lease's start answers 409 with the header that sends its
// step to LeaseRunPath.
func TestLeaseStartSaysAMachineLeaseHoldsAMachine(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 7} //nolint:gosec // a uid fits in 32 bits
	// With no runners, there is nowhere else to send its step.
	h := NewSocketServer(s, SocketOptions{Starter: &fakeStarter{}}).Handler
	if rec := startOnSocket(t, h, `{"lease_id":"lse_machine"}`, &me); rec.Code != http.StatusConflict || rec.Header().Get(HoldsHeader) != "" {
		t.Errorf("a machine lease's start with no runners: %d, %q", rec.Code, rec.Header().Get(HoldsHeader))
	}
	h = NewSocketServer(s, SocketOptions{Starter: &fakeStarter{}, Stepper: &fakeStepper{}}).Handler
	rec := startOnSocket(t, h, `{"lease_id":"lse_machine"}`, &me)
	if rec.Code != http.StatusConflict || rec.Header().Get(HoldsHeader) != "machine" {
		t.Errorf("a machine lease's start: %d, %q", rec.Code, rec.Header().Get(HoldsHeader))
	}
	rec = startOnSocket(t, h, `{"lease_id":"lse_started"}`, &me)
	if rec.Header().Get(HoldsHeader) != "" {
		t.Errorf("a running lease's start says it holds %q", rec.Header().Get(HoldsHeader))
	}
}

// bigStepper streams one output chunk of 200 KiB, after waiting long
// enough for a keep-alive line, then the end.
type bigStepper struct{ wait time.Duration }

func (b bigStepper) Run(_ context.Context, _ lease.Holder, _ string, _ steprun.Step, send func(*runnerv1.RunEvent) error) error {
	time.Sleep(b.wait)
	if err := send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Data: bytes.Repeat([]byte("x"), 200<<10)}}}); err != nil {
		return err
	}
	return send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{}}})
}

// A long chunk of output is split into lines of at most 64 KiB, and a step
// that says nothing for a while gets empty lines that keep the answer
// open.
func TestLeaseRunSplitsOutputAndKeepsTheAnswerOpen(t *testing.T) {
	was := keepAlive
	keepAlive = 10 * time.Millisecond
	t.Cleanup(func() { keepAlive = was })
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	h := NewSocketServer(s, SocketOptions{Stepper: bigStepper{wait: 300 * time.Millisecond}}).Handler
	rec := runOnSocket(t, h, `{"lease_id":"lse_ok","argv":["make"]}`)
	var empty, outputs, total int
	sc := bufio.NewScanner(rec.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l RunLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		switch {
		case l.Output != nil:
			outputs++
			total += len(l.Output.Data)
			if len(l.Output.Data) > maxRunChunk {
				t.Errorf("a line holds %d bytes of output", len(l.Output.Data))
			}
		case l.Exited == nil && l.Error == "" && l.Started == nil:
			empty++
		}
	}
	if outputs != 4 || total != 200<<10 || empty == 0 {
		t.Errorf("%d output lines of %d bytes, %d empty lines", outputs, total, empty)
	}
}

// Over HTTPS, a step is sent only behind the agent's token.
func TestLeaseRunOverHTTPSNeedsAToken(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	g, err := agent.New(agent.Config{Resource: testResource, AuthorizationServers: []string{"https://as.example.test"},
		Agents: []config.Agent{{Name: "build-bot", Issuer: "https://as.example.test", ClientID: "build-bot", Owner: "ops", Customer: "acme"}}})
	if err != nil {
		t.Fatal(err)
	}
	stepper := &fakeStepper{}
	h, err := NewHTTPSHandler(s, g, HTTPSOptions{Stepper: stepper})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://dy.example.test"+LeaseRunPath,
		strings.NewReader(`{"lease_id":"lse_ok","argv":["make"]}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || stepper.step.Argv != nil {
		t.Errorf("no token: %d, ran %v", rec.Code, stepper.step.Argv)
	}
}
