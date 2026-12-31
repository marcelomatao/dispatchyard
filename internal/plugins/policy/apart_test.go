package policy

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
)

// This test's own program is the plugin's, when it is started for one call.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "watched" {
		go watchMemory()
		_, _ = words{}.Parse(context.Background(), "fill")
	}
	if len(os.Args) == 3 && os.Args[1] == callArg {
		maxData = 512 << 20 // the race detector needs more than a plugin does
		os.Exit(oneCall(os.Args[2], &server{language: words{}}, os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

func TestApart(t *testing.T) {
	a := newApart(os.Args[0])
	b := &policyv1.Blocker{Options: []string{"retry", "stop"}}
	for text, want := range map[string]string{"retry": "retry", "retry stop": ""} {
		if r, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: text}); err != nil || r.GetProblem() != "" {
			t.Errorf("Check of %q = %v, %v", text, r, err)
		}
		if r, err := a.Decide(t.Context(), &policyv1.DecideRequest{Policy: text, Blocker: b}); err != nil || r.GetOption() != want || r.GetProblem() != "" {
			t.Errorf("Decide by %q = %v, %v; want %q", text, r, err, want)
		}
	}
	if r, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: "broken"}); err != nil || r.GetProblem() != "no such word" {
		t.Errorf("Check of a broken policy = %v, %v", r, err)
	}
	if _, err := a.Decide(t.Context(), &policyv1.DecideRequest{Policy: "broken", Blocker: b}); status.Code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "no such word") {
		t.Errorf("Decide by a broken policy = %v, want InvalidArgument", err)
	}
}

// A policy that does not end, or that fills the memory, ends with its call,
// and the next call is answered. It is then not run again for a while. Where
// the system limits memory, a policy that fills it ends before its time.
func TestApartEndsWhatDoesNot(t *testing.T) {
	a := newApart(os.Args[0])
	for _, text := range []string{"hang", "fill"} {
		start := time.Now()
		r, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: text})
		if took := time.Since(start); err != nil || r.GetProblem() != errEnded.Error() || took > policyWait || text == "fill" && runtime.GOOS == "linux" && took > wait {
			t.Errorf("Check of %q = %v, %v after %v", text, r, err, took)
		}
		start = time.Now()
		if r, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: text}); err != nil || r.GetProblem() != errEnded.Error() || time.Since(start) > wait/10 {
			t.Errorf("Check of %q again = %v, %v after %v", text, r, err, time.Since(start))
		}
	}
	if r, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: "retry"}); err != nil || r.GetProblem() != "" {
		t.Errorf("Check after them = %v, %v", r, err)
	}
	for id := range a.endless {
		a.endless[id] = time.Now()
	}
	if a.rests(sha256.Sum256([]byte("hang"))) || len(a.endless) != 0 {
		t.Errorf("once their rest is over, %d policies rest", len(a.endless))
	}
}

// Where the system limits no memory, the process ends itself.
func TestWatchMemory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var ended *exec.ExitError
	if err := exec.CommandContext(ctx, os.Args[0], "watched").Run(); !errors.As(err, &ended) || ended.ExitCode() != overCode { //nolint:gosec // this program itself
		t.Errorf("a process that fills its memory ended with %v, want code %d", err, overCode)
	}
}

// What ended a call's process and is not the policy is not held against it.
func TestApartTellsWhatEndedACall(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		want   codes.Code
	}{
		"killed by another": {"kill -9 $$", codes.Unavailable},
		"never began":       {"exit 1", codes.Unavailable},
	} {
		program := filepath.Join(t.TempDir(), "plugin")
		if err := os.WriteFile(program, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil { //nolint:gosec // a program
			t.Fatal(err)
		}
		a := newApart(program)
		if _, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: "retry"}); status.Code(err) != tc.want || len(a.endless) != 0 {
			t.Errorf("%s: Check = %v, want %v, and %d policies rest", name, err, tc.want, len(a.endless))
		}
	}
	a := newApart(os.Args[0])
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := a.Check(ctx, &policyv1.CheckRequest{Policy: "hang"}); status.Code(err) != codes.DeadlineExceeded || len(a.endless) != 0 {
		t.Errorf("when the caller's time is up: Check = %v, and %d policies rest", err, len(a.endless))
	}
}

func TestApartWithoutItsProgram(t *testing.T) {
	a := newApart(t.TempDir() + "/gone")
	if _, err := a.Check(t.Context(), &policyv1.CheckRequest{Policy: "retry"}); status.Code(err) != codes.Internal {
		t.Errorf("Check = %v, want Internal", err)
	}
}
