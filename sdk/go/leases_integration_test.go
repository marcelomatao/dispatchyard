//go:build integration

package dispatchyard_test

import (
	"context"
	"errors"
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
	stepFailed := errors.New("the tests failed")
	var held dispatchyard.Lease
	err = c.WithLease(ctx, in, func(_ context.Context, l dispatchyard.Lease) error {
		held = l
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
}
