package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/modelkey"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// recordingVault issues keys named after their lease and records revokes.
type recordingVault struct {
	mu      sync.Mutex
	revoked []string
}

func (v *recordingVault) IssueKey(_ context.Context, _ eventlog.CustomerID, id, _ string, _ time.Duration) (modelkey.Issued, error) {
	return modelkey.Issued{Wrapped: "s.wrap", Key: lease.Key{ID: "keys/" + id}}, nil
}

func (v *recordingVault) RevokeKey(_ context.Context, _ eventlog.CustomerID, _, keyID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.revoked = append(v.revoked, keyID)
	return nil
}

// The sessions' starter starts a model call with the vault's key, and the
// sweeper revokes the key once its lease is released.
func TestSweeperRevokesTheKeysOfReleasedModelCalls(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	store := memory.New()
	ctx := t.Context()
	s, err := agentsession.New(store, agentsession.Options{HeartbeatEvery: time.Hour}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	h := lease.Holder{Customer: acme, SessionID: s.ID, Agent: "build-bot", Owner: "ops"}
	leases := lease.NewService(store, lease.Options{})
	l, err := leases.Request(ctx, h, lease.Step{Kind: "model_call", Repo: "r", Command: "c"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Grant(ctx, acme, l.ID, "", "openai"); err != nil {
		t.Fatal(err)
	}
	vault := &recordingVault{}
	sessions := AgentSessions{Store: store, Vault: vault, VaultAddress: "https://bao.example.com"}
	started, err := sessions.starter().Start(ctx, h, l.ID, nil)
	if err != nil || started.Wrapped != "s.wrap" || started.VaultAddress != "https://bao.example.com" {
		t.Fatalf("started %+v, %v", started, err)
	}
	if _, err := leases.Release(ctx, h, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	head, err := store.Head(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	sessions.Ticks = ticks
	stop := sessions.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- time.Now()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := store.Wait(wait, acme, head.Seq); err != nil {
		t.Fatalf("no event after the sweep: %v", err)
	}
	var got lease.Lease
	if err := leases.Read(ctx, acme, func(v *lease.View) { got, _ = v.Lease(l.ID) }); err != nil {
		t.Fatal(err)
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if !got.KeyRevoked || len(vault.revoked) != 1 || vault.revoked[0] != "keys/"+l.ID {
		t.Errorf("revoked %v; the lease's key revoked: %v", vault.revoked, got.KeyRevoked)
	}
}

// With no log there is nothing to start leases in.
func TestNoStarterWithoutALog(t *testing.T) {
	if s := (AgentSessions{}).starter(); s != nil {
		t.Errorf("a starter with no log: %v", s)
	}
}

// Steps are sent to the broker only for machines that have runners.
func TestAStepperOnlyWithRunners(t *testing.T) {
	if s := (AgentSessions{Store: memory.New()}).stepper(nil); s != nil {
		t.Errorf("a stepper with no runners: %v", s)
	}
	if s := (AgentSessions{Runners: map[steprun.Machine]steprun.Runner{{Customer: "acme", Name: "builder-1"}: {Name: "ssh"}}}).stepper(nil); s != nil {
		t.Errorf("a stepper with no log: %v", s)
	}
	if s := (AgentSessions{Store: memory.New(), Runners: map[steprun.Machine]steprun.Runner{{Customer: "acme", Name: "builder-1"}: {Name: "ssh"}}}).stepper(nil); s == nil {
		t.Error("no stepper with a runner")
	}
}
