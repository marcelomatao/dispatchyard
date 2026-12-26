//go:build integration

package dispatchyard_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// Over a real broker's socket: with no machine reported, WithLease's lease
// is queued and given up; once a machine has room, the step runs under a
// granted lease, and a failing step still releases it.
func TestIntegrationWithLeaseOverTheSocket(t *testing.T) {
	b := newRealBroker(t)
	pub := b.signer.PublicKey()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint: dispatchyard.Socket(b.sock), TrustedKeys: []verify.Key{{ID: pub.ID, PublicKey: pub.Key}}, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "sdk lease test"})
	if err != nil {
		t.Fatal(err)
	}
	in := dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "test", Repo: "dispatchyard", Command: "make check"}
	run := func(context.Context, dispatchyard.Lease) error {
		t.Error("the step ran under a queued lease")
		return nil
	}
	var queued *dispatchyard.QueuedError
	if err := c.WithLease(ctx, in, run); !errors.As(err, &queued) {
		t.Fatalf("with no machine: %v, want queued", err)
	}
	if err := resource.NewService(b.log, time.Now).ReportMachine(ctx, mcptransport.LocalCustomer, "node:builder-1",
		resource.Machine{Name: "builder-1", Memory: resource.Amount{Total: 64 << 30, Free: 60 << 30},
			Disk: resource.Amount{Total: 500 << 30, Free: 400 << 30}}); err != nil {
		t.Fatal(err)
	}
	// The step commits once in its repository, then fails: the release
	// still goes, with the commit's size.
	in.Dir = t.TempDir()
	repo := func(args ...string) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", in.Dir, "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repo("init", "-q")
	repo("commit", "-q", "--allow-empty", "-m", "start")
	stepFailed := errors.New("the tests failed")
	var held dispatchyard.Lease
	err = c.WithLease(ctx, in, func(_ context.Context, l dispatchyard.Lease) error {
		held = l
		if err := os.WriteFile(filepath.Join(in.Dir, "a.txt"), []byte("one\ntwo\n"), 0o600); err != nil {
			return err
		}
		repo("add", "-A")
		repo("commit", "-q", "-m", "add a")
		return stepFailed
	})
	if !errors.Is(err, stepFailed) || held.State != "granted" {
		t.Fatalf("with room: %v under %+v, want the step's error under a granted lease", err, held)
	}
	var got []lease.Lease
	if err := lease.NewService(b.log, lease.Options{}).Read(ctx, mcptransport.LocalCustomer,
		func(v *lease.View) { got = v.Leases() }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("the broker holds %d leases, want 2", len(got))
	}
	for _, l := range got {
		if l.State != lease.Released || l.Reason != lease.ReasonReleased {
			t.Errorf("lease %s is %s (%s), want released by its agent", l.ID, l.State, l.Reason)
		}
	}
	if c := got[1].Change; c == nil || *c.Commits != 1 || *c.LinesAdded != 2 || *c.LinesRemoved != 0 || *c.Files != 1 {
		t.Errorf("the broker recorded change %+v, want one commit of two lines in one file", c)
	}
	if got[0].Change != nil {
		t.Errorf("the queued lease has change %+v, want none", got[0].Change)
	}
}

// Over a real broker's socket: a step whose lease is queued, with no
// machine reported, waits for its grant; once a machine reports room and
// the leader's sweep admits the queue (as Admit does here, since this
// broker runs no sweeper), the helper hears of the grant through
// subscribe, and the step runs under it.
func TestIntegrationWithLeaseWaitsForTheGrant(t *testing.T) {
	b := newRealBroker(t)
	pub := b.signer.PublicKey()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint: dispatchyard.Socket(b.sock), TrustedKeys: []verify.Key{{ID: pub.ID, PublicKey: pub.Key}}, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "sdk wait test"})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(2 * time.Second)
		if err := resource.NewService(b.log, time.Now).ReportMachine(context.WithoutCancel(ctx), mcptransport.LocalCustomer,
			"node:builder-1", resource.Machine{Name: "builder-1", Memory: resource.Amount{Total: 64 << 30, Free: 60 << 30},
				Disk: resource.Amount{Total: 500 << 30, Free: 400 << 30}}); err != nil {
			t.Error(err)
		}
		granted, err := lease.NewService(b.log, lease.Options{}).Admit(context.WithoutCancel(ctx), mcptransport.LocalCustomer)
		if err != nil || granted != 1 {
			t.Errorf("the sweep's Admit granted %d leases: %v, want 1", granted, err)
		}
	}()
	start := time.Now()
	var held dispatchyard.Lease
	err = c.WithLease(ctx, dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "test", Repo: "dispatchyard",
		Command: "make check", Wait: 45 * time.Second}, func(_ context.Context, l dispatchyard.Lease) error {
		held = l
		return nil
	})
	if err != nil || held.State != "granted" {
		t.Fatalf("WithLease = %v under %+v, want the step run under its granted lease", err, held)
	}
	t.Logf("the step ran %v after it asked, its lease granted by the sweep", time.Since(start).Round(time.Second))
	var got []lease.Lease
	if err := lease.NewService(b.log, lease.Options{}).Read(ctx, mcptransport.LocalCustomer,
		func(v *lease.View) { got = v.Leases() }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != lease.Released || got[0].Reason != lease.ReasonReleased {
		t.Fatalf("the broker holds %+v, want one lease, released by its agent", got)
	}
}

// A real broker takes what a model call is for with its lease, and how it
// went after the release.
func TestIntegrationAModelCallsClassAndOutcome(t *testing.T) {
	b := newRealBroker(t)
	pub := b.signer.PublicKey()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint: dispatchyard.Socket(b.sock), TrustedKeys: []verify.Key{{ID: pub.ID, PublicKey: pub.Key}}, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "sdk class test"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := c.RequestLease(ctx, dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "model_call", Repo: "r", Command: "review",
		TaskClass: "code-review", Level: "B", CanWait: true})
	if err != nil {
		t.Fatal(err)
	}
	leases := lease.NewService(b.log, lease.Options{})
	if _, err := leases.Grant(ctx, mcptransport.LocalCustomer, l.ID, "", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Start(ctx, mcptransport.LocalCustomer, "agent:test", l.ID); err != nil {
		t.Fatal(err)
	}
	for _, in := range []dispatchyard.ReleaseInput{{LeaseID: l.ID}, {LeaseID: l.ID, Outcome: "succeeded"}} {
		if _, err := c.Release(ctx, in); err != nil {
			t.Fatalf("Release %+v: %v", in, err)
		}
	}
	if err := leases.Read(ctx, mcptransport.LocalCustomer, func(v *lease.View) {
		if got, _ := v.Lease(l.ID); got.Step.TaskClass != "code-review" || got.Step.Level != "B" || !got.Step.CanWait || got.Outcome != lease.Succeeded {
			t.Errorf("the broker holds %+v", got)
		}
	}); err != nil {
		t.Fatal(err)
	}
}
