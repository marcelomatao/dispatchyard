package mcptransport

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func testKeys(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

func newBlockerTools(t *testing.T, store eventlog.Store, clock *fakeClock) *tools {
	t.Helper()
	return newToolSet(ServerOptions{
		Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3, Keys: testKeys(t),
	})
}

// raiseInput is a blocker in session id, its evidence seen at seen.
func raiseInput(id string, seen time.Time) blocker.Input {
	src := "go test ./..."
	return blocker.Input{
		SessionID: id, Question: "Deploy to staging?", Options: []string{"yes", "no"},
		HoldsUp: "the staging deploy", Level: "C",
		Evidence: []blocker.EvidenceInput{{SeenAt: timestamp(seen), Text: "all tests pass", Source: &src}},
	}
}

// raise_blocker records the blocker in the caller's own log and returns
// its id; the same blocker raised again returns the same id and records
// nothing.
func TestRaiseBlockerRecordsTheCallersBlocker(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newBlockerTools(t, store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := callAs(t, ts.raiseBlocker(), &buildBot, raiseInput(reg.SessionID, t0))
	if err != nil {
		t.Fatalf("raise_blocker: %v", err)
	}
	if !strings.HasPrefix(out.BlockerID, "blk_") {
		t.Errorf("raise_blocker = %+v", out)
	}
	again, err := callAs(t, ts.raiseBlocker(), &buildBot, raiseInput(reg.SessionID, t0))
	if err != nil || again.BlockerID != out.BlockerID {
		t.Errorf("raised again = %+v, %v; want %s", again, err, out.BlockerID)
	}
	events, err := store.Read(t.Context(), "acme", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Type != blocker.RaisedType || events[1].Subject != out.BlockerID ||
		events[1].Actor != "agent:build-bot" {
		t.Errorf("acme's log: %+v", events)
	}
}

// Each refusal tells the agent what to do next, and echoes none of the
// blocker's text.
func TestRaiseBlockerRefusals(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newBlockerTools(t, store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	docsBot := Caller{Customer: "acme", Agent: "docs-bot", Owner: "ops"}
	stale := raiseInput(reg.SessionID, t0.Add(-time.Hour))
	alike := raiseInput(reg.SessionID, t0)
	alike.Options = []string{"use ghp_FAKEexample000000000000000000000000X", "use ghp_FAKEexample111111111111111111111111X"}
	cases := []struct {
		name   string
		caller *Caller
		in     blocker.Input
		want   string
	}{
		{"no caller", nil, raiseInput(reg.SessionID, t0), "cannot tell who is calling"},
		{"no such session", &buildBot, raiseInput("nope", t0), "no session nope of this agent: call register"},
		{"another agent's session", &docsBot, raiseInput(reg.SessionID, t0),
			"no session " + reg.SessionID + " of this agent"},
		{"stale evidence", &buildBot, stale, "recheck your last step"},
		{"options alike once masked", &buildBot, alike, "are the same once secrets are masked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callAs(t, ts.raiseBlocker(), tc.caller, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("raise_blocker: %v, want %q", err, tc.want)
			}
			for _, text := range []string{"Deploy to staging", "all tests pass", "ghp_FAKE"} {
				if strings.Contains(err.Error(), text) {
					t.Errorf("the error %q echoes the blocker's text", err)
				}
			}
		})
	}
	clock.Advance(30 * time.Second)
	_, err = callAs(t, ts.raiseBlocker(), &buildBot, raiseInput(reg.SessionID, clock.Now()))
	if err == nil || !strings.Contains(err.Error(), "session "+reg.SessionID+" is stale: call heartbeat") {
		t.Errorf("a stale session: %v", err)
	}
	if events, err := store.Read(t.Context(), "acme", 1, 10); err != nil || len(events) != 1 {
		t.Errorf("acme's log holds %d events (%v), want only the registration", len(events), err)
	}
}

// Without keys to seal with, or a log to record in, the tool says it is not
// available; a failing log is the broker's failure, named without
// internals.
func TestRaiseBlockerNotAvailable(t *testing.T) {
	clock := &fakeClock{now: t0}
	for name, ts := range map[string]*tools{
		"no keys": newToolSet(ServerOptions{Log: memory.New(), Clock: clock.Now}),
		"no log":  newToolSet(ServerOptions{Clock: clock.Now, Keys: testKeys(t)}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callAs(t, ts.raiseBlocker(), &buildBot, raiseInput("s1", t0))
			if err == nil || !strings.Contains(err.Error(), "raise_blocker is not available") {
				t.Errorf("raise_blocker: %v", err)
			}
		})
	}
	ts := newBlockerTools(t, failingLog{}, clock)
	_, err := callAs(t, ts.raiseBlocker(), &buildBot, raiseInput("s1", t0))
	if err == nil || !strings.Contains(err.Error(), "could not record") || strings.Contains(err.Error(), "/var/lib") {
		t.Errorf("raise_blocker on a failing log: %v", err)
	}
}
