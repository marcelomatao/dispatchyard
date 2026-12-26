package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/stepsign"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// machineBroker answers every start as a machine lease's, and runs each
// lease's step as its id says, on a unix socket.
func machineBroker(t *testing.T) string { t.Helper(); return machineBrokerWith(t, nil) }

// machineBrokerWith is machineBroker, whose runner checks lse_signed's step
// with signedBy: it exits 0 when it is signed, and 9 when not.
func machineBrokerWith(t *testing.T, signedBy *stepsign.Checker) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dyb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "mcp.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+mcptransport.LeaseStartPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(mcptransport.HoldsHeader, "machine")
		http.Error(w, "the lease holds a machine", http.StatusConflict)
	})
	mux.HandleFunc("POST "+mcptransport.LeaseRunPath, func(w http.ResponseWriter, r *http.Request) {
		var in mcptransport.LeaseRunRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		lines := map[string][]mcptransport.RunLine{
			"lse_ok": {
				{Started: &mcptransport.RunStarted{Unit: "dy-lse_ok.scope"}},
				{Output: &mcptransport.RunOutput{Stream: "stdout", Data: []byte(strings.Join(in.Argv, " ") + "\n")}},
				{Output: &mcptransport.RunOutput{Stream: "stderr", Data: []byte("oops\n")}},
				{Exited: &mcptransport.RunExited{Code: 3}},
			},
			"lse_killed": {{Exited: &mcptransport.RunExited{Code: -1, Signal: "KILL"}}},
			"lse_cut":    {{Started: &mcptransport.RunStarted{Unit: "u"}}, {Error: "the runner did not say how the step ended"}},
			"lse_short":  {{Started: &mcptransport.RunStarted{Unit: "u"}}},
		}[in.LeaseID]
		if in.LeaseID == "lse_signed" {
			if len(in.Signature) > 0 && in.Machine != "builder-1" {
				w.Header().Set(mcptransport.MachineHeader, "builder-1")
				http.Error(w, "not signed for the lease's machine", http.StatusConflict)
				return
			}
			// The broker passes the signature on: as the runner, check it.
			err := signedBy.Check("acme", stepsign.Step{Lease: in.LeaseID, Machine: "builder-1", Argv: in.Argv}, stepsign.Signature{At: time.Unix(0, in.SignedAt), Sig: in.Signature})
			lines = []mcptransport.RunLine{{Exited: &mcptransport.RunExited{Code: map[bool]int32{true: 0, false: 9}[err == nil]}}}
		}
		if lines == nil {
			http.Error(w, "lease "+in.LeaseID+"'s machine has no runner", http.StatusConflict)
			return
		}
		for _, l := range lines {
			_ = json.NewEncoder(w).Encode(l)
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return path
}

func execHere(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var o, e bytes.Buffer
	code = runExec(t.Context(), args, &o, &e)
	return o.String(), e.String(), code
}

// A machine lease's step goes to the broker, which runs it on its machine
// through its runner: exec writes what it wrote and ends with its code,
// and the program need not be on this machine.
func TestExecSendsAMachineLeasesStepToTheBroker(t *testing.T) {
	socket := machineBroker(t)
	out, errOut, code := execHere(t, "--lease", "lse_ok", "--broker-socket", socket, "--", "a-program-not-here", "it's")
	if code != 3 || out != "a-program-not-here it's\n" || errOut != "oops\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, _, code := execHere(t, "--lease", "lse_killed", "--broker-socket", socket, "--", "make"); code != 128+9 {
		t.Errorf("a step killed: exit %d, want %d", code, 128+9)
	}
	for lease, want := range map[string]string{
		"lse_cut":      "did not say how the step ended",
		"lse_short":    "it may still run",
		"lse_norunner": "has no runner",
	} {
		if _, errOut, code := execHere(t, "--lease", lease, "--broker-socket", socket, "--", "make"); code != 1 ||
			!strings.Contains(errOut, want) {
			t.Errorf("%s: exit %d, %q; want 1 and %q", lease, code, errOut, want)
		}
	}
	if _, errOut, code := execHere(t, "--lease", "lse_ok", "--broker-socket", socket, "--key-env", "X=password", "--", "make"); code != 2 ||
		!strings.Contains(errOut, "holds a machine") {
		t.Errorf("--key-env for a machine lease: exit %d, %q", code, errOut)
	}
}

// The key that keys step makes signs a step that a runner with its public
// half runs; without the key, the runner refuses it.
func TestExecSignsAStepWithTheAgentsKey(t *testing.T) {
	key := filepath.Join(t.TempDir(), "step.key")
	var out, errOut bytes.Buffer
	if code := Run(t.Context(), []string{"keys", "step", "--out", key}, "dev", &out, &errOut); code != 0 {
		t.Fatalf("keys step: exit %d: %s", code, errOut.String())
	}
	_, line, ok := strings.Cut(out.String(), "\nCUSTOMER=")
	if !ok {
		t.Fatalf("keys step printed no step_keys line:\n%s", out.String())
	}
	checker, err := stepsign.NewChecker("acme="+line, nil)
	if err != nil {
		t.Fatal(err)
	}
	socket := machineBrokerWith(t, checker)
	if _, errOut, code := execHere(t, "--lease", "lse_signed", "--broker-socket", socket, "--step-key", key, "--", "make", "it's"); code != 0 {
		t.Errorf("a signed step: exit %d, %q", code, errOut)
	}
	if _, errOut, code := execHere(t, "--lease", "lse_signed", "--broker-socket", socket, "--step-key", key, "--", "a-program-not-here"); code != 0 {
		t.Errorf("a signed step whose program is only on its machine: exit %d, %q", code, errOut)
	}
	if _, _, code := execHere(t, "--lease", "lse_signed", "--broker-socket", socket, "--", "make"); code != 9 {
		t.Errorf("an unsigned step: exit %d, want the runner's refusal", code)
	}
	if _, errOut, code := execHere(t, "--lease", "lse_signed", "--broker-socket", socket, "--step-key", key+"x", "--", "make"); code != 1 ||
		!strings.Contains(errOut, "--step-key") {
		t.Errorf("no such key: exit %d, %q", code, errOut)
	}
	for _, args := range [][]string{{"keys", "step"}, {"keys", "step", "--out", key, "more"}} {
		if code := Run(t.Context(), args, "dev", &out, &errOut); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if code := Run(t.Context(), []string{"keys", "step", "--out", key}, "dev", &out, &errOut); code != 1 {
		t.Errorf("over a key that is there: exit %d, want 1", code)
	}
}

// A step whose program is not here is sent to the broker first, which
// refuses any lease but a machine's without starting it: exec then says
// the program is missing.
func TestExecWithAMissingProgramStartsNothingElse(t *testing.T) {
	socket := machineBroker(t)
	if _, errOut, code := execHere(t, "--lease", "lse_norunner", "--broker-socket", socket, "--", "a-program-not-here"); code != 127 ||
		!strings.Contains(errOut, "a-program-not-here") {
		t.Errorf("exit %d, %q; want 127 for the missing program", code, errOut)
	}
}

// A broker that writes nothing for the idle time ends the run: the
// step's end is not known.
func TestExecGivesUpOnASilentBroker(t *testing.T) {
	quiet := make(chan struct{})
	t.Cleanup(func() { close(quiet) })
	r := &idleReader{r: blockingReader(quiet), idle: 20 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	r.cancel = cancel
	go func() { _, _ = r.Read(make([]byte, 1)) }()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a silent answer was not given up on")
	}
}

// blockingReader reads nothing until it is closed.
type blockingReader chan struct{}

func (b blockingReader) Read([]byte) (int, error) { <-b; return 0, io.EOF }
