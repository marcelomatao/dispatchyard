//go:build integration

package sqlite_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// childEnv, when set to a database path, turns the test binary into the
// writer that TestIntegrationKillDuringWrite kills.
const childEnv = "DISPATCHYARD_SQLITE_KILL_CHILD"

const killCustomer eventlog.CustomerID = "acme"

// init has the test binary act as the writer child when childEnv names a log.
func init() {
	beforeTests = func() {
		if path := os.Getenv(childEnv); path != "" {
			os.Exit(runWriter(path))
		}
	}
}

// runWriter appends batches to the log at path until it is killed, and prints
// "committed <seq>" after each append returns, so every printed seq is one
// the store said it had committed.
func runWriter(path string) int {
	ctx := context.Background()
	s, err := sqlite.Open(ctx, path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "writer:", err)
		return 1
	}
	h, err := s.Head(ctx, killCustomer)
	if err != nil {
		fmt.Fprintln(os.Stderr, "writer:", err)
		return 1
	}
	for {
		batch := killBatch(h)
		if err := s.Append(ctx, h, batch); err != nil {
			fmt.Fprintln(os.Stderr, "writer:", err)
			return 1
		}
		h = batch[len(batch)-1].Anchor()
		fmt.Printf("committed %d\n", h.Seq)
	}
}

// killBatch returns the batch the writer appends after anchor. It depends on
// nothing else, so the test can rebuild the whole log the writer made: one to
// four events, each with 16 KiB of data, so a write takes long enough to be
// cut in the middle.
func killBatch(after eventlog.Anchor) []eventlog.Event {
	events := make([]eventlog.Event, 1+after.Seq%4)
	for i := range events {
		seq := after.Seq + uint64(i) + 1
		e := eventlog.Event{
			ID:              "kill-" + strconv.FormatUint(seq, 10),
			Source:          "/sqlite/killtest",
			Type:            "dev.dispatchyard.killtest",
			Time:            time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Millisecond),
			DataContentType: "application/octet-stream",
			Data:            bytes.Repeat([]byte{byte(seq)}, 16<<10),
			Customer:        killCustomer,
			Actor:           "killtest",
			SchemaVersion:   1,
		}
		events[i] = e.Seal(after)
		after = events[i].Anchor()
	}
	return events
}

// TestIntegrationKillDuringWrite kills a writer process with SIGKILL while it
// appends, eight times over the same file, and checks after each kill that
// the reopened log holds every append the writer reported, whole batches
// only, with the exact bytes written and an unbroken chain.
//
// Each kill comes a different short delay after the writer's latest report,
// so that it falls at a different point of an append (in the inserts, in the
// commit, between appends) rather than always just after a report. Where it
// falls only changes which case a round covers; every round's checks hold
// wherever it falls.
func TestIntegrationKillDuringWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	for round := range 8 {
		delay := time.Duration(round) * 300 * time.Microsecond
		reported := killWriter(t, path, 5+3*round, delay)
		got := checkLog(t, path, reported)
		t.Logf("round %d: killed %v after a report; writer reported seq %d committed, log ends at seq %d",
			round, delay, reported, got)
	}
}

// killWriter starts the writer on path, kills it with SIGKILL delay after it
// has reported killAfter appends, and returns the last seq it reported.
func killWriter(t *testing.T, path string, killAfter int, delay time.Duration) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), childEnv+"="+path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := make(chan error, 1)
	var last uint64
	n := 0
	sc := bufio.NewScanner(stdout)
	// Read to the end: lines printed before the kill landed are still
	// commits the writer reported.
	for sc.Scan() {
		seq, err := strconv.ParseUint(strings.TrimPrefix(sc.Text(), "committed "), 10, 64)
		if err != nil || seq <= last {
			_ = cmd.Process.Kill()
			t.Fatalf("writer printed %q after seq %d", sc.Text(), last)
		}
		last = seq
		if n++; n == killAfter {
			time.AfterFunc(delay, func() { killed <- cmd.Process.Kill() })
		}
	}
	err = cmd.Wait()
	if n < killAfter {
		t.Fatalf("writer stopped after %d appends, before the test killed it: %v; stderr:\n%s", n, err, stderr.String())
	}
	if kerr := <-killed; kerr != nil {
		t.Fatalf("kill the writer: %v", kerr)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("writer ended with %v, want killed; stderr:\n%s", err, stderr.String())
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("writer ended with %v, want SIGKILL; stderr:\n%s", err, stderr.String())
	}
	return last
}

// checkLog reopens the log at path and checks it holds every seq up to
// reported, ends on a batch boundary, verifies as a chain and is exactly
// what the writer meant to write. It returns the log's last seq.
func checkLog(t *testing.T, path string, reported uint64) uint64 {
	t.Helper()
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("reopen after the kill: %v", err)
	}
	defer s.Close() //nolint:errcheck // test cleanup
	h, err := s.Head(t.Context(), killCustomer)
	if err != nil {
		t.Fatal(err)
	}
	if h.Seq < reported {
		t.Fatalf("log ends at seq %d, but the writer reported seq %d committed", h.Seq, reported)
	}
	var got []eventlog.Event
	for {
		page, err := s.Read(t.Context(), killCustomer, uint64(len(got))+1, 64)
		if err != nil {
			t.Fatalf("read after the kill: %v", err)
		}
		if len(page) == 0 {
			break
		}
		got = append(got, page...)
	}
	if err := eventlog.VerifyChain(eventlog.Anchor{}, got); err != nil {
		t.Fatalf("chain after the kill: %v", err)
	}
	if uint64(len(got)) != h.Seq || got[len(got)-1].Anchor() != h {
		t.Fatalf("read %d events, but the head is %+v", len(got), h)
	}
	var want []eventlog.Event
	for a := (eventlog.Anchor{}); a.Seq < h.Seq; a = want[len(want)-1].Anchor() {
		want = append(want, killBatch(a)...)
	}
	if len(want) != len(got) {
		t.Fatalf("log ends at seq %d, inside the batch that ends at seq %d", h.Seq, len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("event seq %d differs from what the writer wrote", want[i].Seq)
		}
	}
	return h.Seq
}
