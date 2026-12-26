package modelkey

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const acme = eventlog.CustomerID("acme")

// A step that got its key from the vault itself starts with no key from the
// broker, which revokes that key as its account's once the lease is
// released. A key of another lease is refused.
func TestStartWithTheStepsOwnKey(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	id, other := f.granted(t, h), f.granted(t, h)
	own := &lease.Key{ID: "openai/creds/step/own", ExpiresAt: f.now.Add(time.Hour)}
	got, err := f.svc.Start(t.Context(), h, id, own)
	if err != nil {
		t.Fatal(err)
	}
	if got.Wrapped != "" || got.Lease.State != lease.Running || got.Lease.KeyID != own.ID || len(f.vault.issued) != 0 {
		t.Errorf("started %+v, issued %v; want no key from the broker", got, f.vault.issued)
	}
	if _, err := f.svc.Start(t.Context(), h, other, own); !errors.Is(err, lease.ErrMove) {
		t.Errorf("a lease with another's key: %v, want ErrMove", err)
	}
	if _, err := f.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 1 ||
		!slices.Equal(f.vault.revoked, []string{own.ID}) || !slices.Equal(f.vault.revokedFor, []string{"acme/openai"}) {
		t.Errorf("revoked %d, %v: %v for %v", n, err, f.vault.revoked, f.vault.revokedFor)
	}
}

// fakeVault issues numbered keys and records what it revoked.
type fakeVault struct {
	issued, revoked []string
	revokedFor      []string
	within          time.Duration
	customer        eventlog.CustomerID
	failIssue       bool
	failRevoke      bool
	// tries counts the revokes asked for, done or not.
	tries int
}

func (f *fakeVault) IssueKey(_ context.Context, c eventlog.CustomerID, id, account string, within time.Duration) (Issued, error) {
	if f.failIssue {
		return Issued{}, errors.New("sealed")
	}
	f.within, f.customer = within, c
	k := account + "/creds/" + id
	f.issued = append(f.issued, k)
	return Issued{Wrapped: "wrap-of-" + k, Key: lease.Key{ID: k}}, nil
}

func (f *fakeVault) RevokeKey(_ context.Context, c eventlog.CustomerID, account, keyID string) error {
	f.tries++
	if f.failRevoke {
		return errors.New("sealed")
	}
	f.revoked = append(f.revoked, keyID)
	f.revokedFor = append(f.revokedFor, string(c)+"/"+account)
	return nil
}

type fixture struct {
	now    time.Time
	store  *memory.Store
	leases *lease.Service
	vault  *fakeVault
	svc    *Service
}

func newFixture(t *testing.T, vault bool) *fixture {
	t.Helper()
	f := &fixture{now: time.Now(), store: memory.New(), vault: &fakeVault{}}
	clock := func() time.Time { return f.now }
	f.leases = lease.NewService(f.store, lease.Options{Clock: clock})
	opts := Options{Address: "https://bao.example.com:8200", Lease: lease.Options{Clock: clock}}
	if vault {
		opts.Vault = f.vault
	}
	f.svc = New(f.store, opts)
	return f
}

// holder registers a session of agent.
func (f *fixture) holder(t *testing.T, agent string) lease.Holder {
	t.Helper()
	s, err := agentsession.New(f.store, agentsession.Options{}).Register(t.Context(),
		agentsession.Agent{Customer: acme, Name: agent, Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return lease.Holder{Customer: acme, SessionID: s.ID, Agent: agent, Owner: "ops"}
}

// granted opens a model call's lease of h, granted the account openai.
func (f *fixture) granted(t *testing.T, h lease.Holder) string {
	t.Helper()
	l, err := f.leases.Request(t.Context(), h, lease.Step{Kind: "model_call", Repo: "r", Command: "c"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Grant(t.Context(), acme, l.ID, "", "openai"); err != nil {
		t.Fatal(err)
	}
	return l.ID
}

func (f *fixture) lease(t *testing.T, id string) lease.Lease {
	t.Helper()
	var l lease.Lease
	if err := f.leases.Read(t.Context(), acme, func(v *lease.View) { l, _ = v.Lease(id) }); err != nil {
		t.Fatal(err)
	}
	return l
}

// A model call starts with a wrap of a new key, which is revoked once its
// lease is released; the log names the key's id and never its wrap.
func TestStartIssuesAndReleaseRevokes(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	id := f.granted(t, h)
	got, err := f.svc.Start(t.Context(), h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Lease.State != lease.Running || got.Wrapped != "wrap-of-openai/creds/"+id ||
		got.VaultAddress != "https://bao.example.com:8200" || f.vault.within != DefaultUnwrapWithin || f.vault.customer != acme {
		t.Fatalf("started %+v, unwrap within %v for %q", got, f.vault.within, f.vault.customer)
	}
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 0 {
		t.Errorf("a running lease's key revoked: %d, %v", n, err)
	}
	if _, err := f.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 1 ||
		!slices.Equal(f.vault.revoked, f.vault.issued) {
		t.Fatalf("revoked %d, %v: %v, want %v", n, err, f.vault.revoked, f.vault.issued)
	}
	if n, _ := f.svc.RevokeReleased(t.Context(), acme); n != 0 {
		t.Errorf("revoked again: %d", n)
	}
	events, err := f.store.Read(t.Context(), acme, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
		if strings.Contains(string(e.Data), "wrap-of-") {
			t.Errorf("event %s holds the wrap: %s", e.Type, e.Data)
		}
	}
	if !slices.Contains(types, lease.TypeKeyIssued) || !slices.Contains(types, lease.TypeKeyRevoked) {
		t.Errorf("the log holds %v, want the key issued and revoked", types)
	}
}

// When the vault issues no key, the step does not start and the lease
// stays granted; a key the vault does not revoke is tried again.
func TestVaultFailures(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	id := f.granted(t, h)
	f.vault.failIssue = true
	if _, err := f.svc.Start(t.Context(), h, id, nil); !errors.Is(err, ErrVault) {
		t.Fatalf("start with no key: %v, want ErrVault", err)
	}
	if l := f.lease(t, id); l.State != lease.Granted {
		t.Fatalf("after no key the lease is %s, want granted", l.State)
	}
	f.vault.failIssue = false
	if _, err := f.svc.Start(t.Context(), h, id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	f.vault.failRevoke = true
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err == nil || n != 0 {
		t.Errorf("a failed revoke: %d, %v", n, err)
	}
	f.vault.failRevoke = false
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 0 || f.vault.tries != 1 {
		t.Errorf("the revoke tried again at once: %d, %v, %d tries", n, err, f.vault.tries)
	}
	f.now = f.now.Add(retryFirst)
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 1 {
		t.Errorf("the revoke tried again later: %d, %v", n, err)
	}
}

// A vault that does not revoke ends the pass, so a vault that is down
// holds up the sweep for one call only, and the key that failed waits
// longer each time while the others get their turn.
func TestAFailedRevokeEndsThePass(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	for range 3 {
		id := f.granted(t, h)
		if _, err := f.svc.Start(t.Context(), h, id, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := f.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
			t.Fatal(err)
		}
	}
	f.vault.failRevoke = true
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err == nil || n != 0 || f.vault.tries != 1 {
		t.Fatalf("a vault that is down: %d, %v, %d tries; want one try", n, err, f.vault.tries)
	}
	if _, err := f.svc.RevokeReleased(t.Context(), acme); err == nil || f.vault.tries != 2 {
		t.Fatalf("the next pass: %v, %d tries; want the next key tried once", err, f.vault.tries)
	}
	f.vault.failRevoke = false
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 1 {
		t.Errorf("the pass once the vault is back: %d, %v; want the key not waiting", n, err)
	}
	f.now = f.now.Add(retryFirst)
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 2 {
		t.Errorf("the pass after the wait: %d, %v; want the two that waited", n, err)
	}
	if got := f.svc.retry; len(got) != 0 {
		t.Errorf("waits kept after the keys were revoked: %v", got)
	}
}

// Another agent can neither start the lease nor get a key for it.
func TestAnotherAgentGetsNoKey(t *testing.T) {
	f := newFixture(t, true)
	id := f.granted(t, f.holder(t, "build-bot"))
	if _, err := f.svc.Start(t.Context(), f.holder(t, "docs-bot"), id, nil); !errors.Is(err, lease.ErrNoLease) {
		t.Errorf("another agent's start: %v, want ErrNoLease", err)
	}
	if len(f.vault.issued) != 0 || f.lease(t, id).State != lease.Granted {
		t.Errorf("issued %v; the lease is %s", f.vault.issued, f.lease(t, id).State)
	}
}

// A key issued for a lease that cannot start, such as one started already,
// is revoked at once.
func TestAKeyForALeaseThatCannotStartIsRevoked(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	id := f.granted(t, h)
	// The lease starts between the check and the start.
	racing := &startingVault{fakeVault: f.vault, start: func() {
		if _, err := f.leases.StartAccount(t.Context(), h, id, nil); err != nil {
			t.Fatal(err)
		}
	}}
	svc := New(f.store, Options{Vault: racing, Address: "https://bao.example.com:8200"})
	if _, err := svc.Start(t.Context(), h, id, nil); !errors.Is(err, lease.ErrMove) {
		t.Fatalf("start: %v, want ErrMove", err)
	}
	if !slices.Equal(f.vault.revoked, f.vault.issued) || len(f.vault.issued) != 1 {
		t.Errorf("issued %v, revoked %v", f.vault.issued, f.vault.revoked)
	}
}

// When that key cannot be revoked either, the error names it for the
// broker's log, and its text, which the agent is answered with, is the
// start's alone.
func TestAKeyThatCannotBeRevokedIsNamed(t *testing.T) {
	f := newFixture(t, true)
	h := f.holder(t, "build-bot")
	id := f.granted(t, h)
	f.vault.failRevoke = true
	racing := &startingVault{fakeVault: f.vault, start: func() {
		if _, err := f.leases.StartAccount(t.Context(), h, id, nil); err != nil {
			t.Fatal(err)
		}
	}}
	_, err := New(f.store, Options{Vault: racing, Address: "https://bao.example.com:8200"}).Start(t.Context(), h, id, nil)
	u, ok := errors.AsType[*UnrevokedError](err)
	if !ok || !errors.Is(err, lease.ErrMove) || u.KeyID != "openai/creds/"+id || u.Revoke == nil {
		t.Fatalf("start: %#v, want an UnrevokedError naming the key", err)
	}
	if strings.Contains(err.Error(), "sealed") {
		t.Errorf("the start's error carries the vault's: %v", err)
	}
}

type startingVault struct {
	*fakeVault
	start func()
}

func (v *startingVault) IssueKey(ctx context.Context, c eventlog.CustomerID, id, account string, within time.Duration) (Issued, error) {
	v.start()
	return v.fakeVault.IssueKey(ctx, c, id, account, within)
}

// With a vault and no address, the vault is asked for no key; a key the step
// got itself is still revoked once its lease is released.
func TestAVaultWithNoAddressOnlyRevokes(t *testing.T) {
	f := newFixture(t, true)
	f.svc = New(f.store, Options{Vault: f.vault, Lease: lease.Options{Clock: func() time.Time { return f.now }}})
	f.vault.failIssue = true
	h := f.holder(t, "build-bot")
	if got, err := f.svc.Start(t.Context(), h, f.granted(t, h), nil); err != nil || got.Wrapped != "" {
		t.Fatalf("a step with no key: %+v, %v", got, err)
	}
	id := f.granted(t, h)
	if _, err := f.svc.Start(t.Context(), h, id, &lease.Key{ID: "openai/creds/step/own", ExpiresAt: f.now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 1 {
		t.Errorf("revoked %d, %v; want the step's own key", n, err)
	}
}

// With no vault a model call starts with no key, and nothing is revoked.
func TestNoVault(t *testing.T) {
	f := newFixture(t, false)
	h := f.holder(t, "build-bot")
	got, err := f.svc.Start(t.Context(), h, f.granted(t, h), nil)
	if err != nil || got.Lease.State != lease.Running || got.Wrapped != "" || got.VaultAddress != "" {
		t.Fatalf("started %+v, %v", got, err)
	}
	if n, err := f.svc.RevokeReleased(t.Context(), acme); err != nil || n != 0 {
		t.Errorf("revoked %d, %v", n, err)
	}
}
