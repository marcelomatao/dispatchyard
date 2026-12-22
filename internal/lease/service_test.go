package lease

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestService(t *testing.T) (*Service, *testClock) {
	t.Helper()
	clock := &testClock{now: t0}
	return NewService(newStore(), Options{Clock: clock.Now}), clock
}

func newStore() *memory.Store { return memory.New() }

func TestRequestOpensALease(t *testing.T) {
	svc, _ := newTestService(t)
	est := Amounts{MemoryBytes: 8 << 30, CPUMillis: 2000}
	l, err := svc.Request(t.Context(), buildBot(), testStep(), est)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.ID, "lse_") || l.State != Requested || l.Agent != "build-bot" || l.Owner != "ops" ||
		l.SessionID != "s1" || l.Step != testStep() || l.Estimate != est || !l.RequestedAt.Equal(t0) {
		t.Errorf("lease = %+v", l)
	}
	var got Lease
	if err := svc.Read(t.Context(), acme, func(v *View) { got, _ = v.Lease(l.ID) }); err != nil || got != l {
		t.Errorf("read back %+v, %v; want %+v", got, err, l)
	}
	other, err := svc.Request(t.Context(), buildBot(), testStep(), Amounts{})
	if err != nil || other.ID == l.ID {
		t.Errorf("a second request: %+v, %v; want a lease of its own", other, err)
	}
}

// The step's text comes from the agent: it is checked, and known secret
// shapes in it are masked before it is stored.
func TestRequestChecksAndMasksTheStep(t *testing.T) {
	svc, _ := newTestService(t)
	secret := "ghp_" + strings.Repeat("a", 36)
	l, err := svc.Request(t.Context(), buildBot(), Step{Kind: "build", Repo: "dispatchyard",
		Command: "GITHUB_TOKEN=" + secret + " make build"}, Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(l.Step.Command, secret) {
		t.Errorf("the command was stored with its secret: %q", l.Step.Command)
	}
	bad := map[string]Step{
		"another kind":           {Kind: "deploy", Repo: "r", Command: "c"},
		"no repo":                {Kind: "test", Command: "c"},
		"no command":             {Kind: "test", Repo: "r"},
		"a long repo":            {Kind: "test", Repo: strings.Repeat("r", MaxRepo+1), Command: "c"},
		"a long command":         {Kind: "test", Repo: "r", Command: strings.Repeat("c", MaxCommand+1)},
		"a command in bad UTF-8": {Kind: "test", Repo: "r", Command: "\xff"},
	}
	for name, step := range bad {
		if _, err := svc.Request(t.Context(), buildBot(), step, Amounts{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := svc.Request(t.Context(), Holder{Customer: acme, Agent: "a"}, testStep(), Amounts{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no session: error = %v, want ErrInvalid", err)
	}
}
