package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

func TestCheckLoopback(t *testing.T) {
	tests := []struct {
		addr string
		ok   bool
	}{
		{addr: "127.0.0.1:7070", ok: true},
		{addr: "127.0.0.1:0", ok: true},
		{addr: "127.8.9.10:80", ok: true},
		{addr: "[::1]:7070", ok: true},
		{addr: "localhost:7070", ok: true},
		{addr: "0.0.0.0:7070"},
		{addr: ":7070"},
		{addr: "[::]:7070"},
		{addr: "192.168.1.10:7070"},
		{addr: "example.invalid:7070"},
		{addr: "127.0.0.1"},
		{addr: ""},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			err := CheckLoopback(tt.addr)
			if (err == nil) != tt.ok {
				t.Errorf("CheckLoopback(%q) = %v, want ok %v", tt.addr, err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrNotLoopback) {
				t.Errorf("CheckLoopback(%q) = %v, want ErrNotLoopback", tt.addr, err)
			}
		})
	}
}

// Run checks its config before it opens any listener.
func TestRunRefusesBadConfig(t *testing.T) {
	allow := grpctransport.LocalOwner{}
	tests := []struct {
		name string
		cfg  Config
		want error
	}{
		{
			name: "public grpc address",
			cfg:  Config{GRPCAddr: "0.0.0.0:0", HTTPAddr: "127.0.0.1:0", Authenticator: allow},
			want: ErrNotLoopback,
		},
		{
			name: "public http address",
			cfg:  Config{GRPCAddr: "127.0.0.1:0", HTTPAddr: ":0", Authenticator: allow},
			want: ErrNotLoopback,
		},
		{
			name: "no authenticator",
			cfg:  Config{GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0"},
			want: errNoAuthenticator,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ready := false
			tt.cfg.Ready = func(Addrs) { ready = true }
			if err := Run(t.Context(), tt.cfg); !errors.Is(err, tt.want) {
				t.Errorf("Run = %v, want %v", err, tt.want)
			}
			if ready {
				t.Error("Run became ready with a bad config")
			}
		})
	}
}

// The metrics page is on loopback too, like the admin API.
func TestRunRefusesPublicMetricsAddr(t *testing.T) {
	err := Run(t.Context(), Config{
		GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MetricsAddr: "0.0.0.0:0",
		Authenticator: grpctransport.LocalOwner{},
		Ready:         func(Addrs) { t.Error("Run became ready with a public metrics address") },
	})
	if !errors.Is(err, ErrNotLoopback) {
		t.Errorf("Run = %v, want ErrNotLoopback", err)
	}
}

// A socket in a directory others can reach is refused before any listener
// opens.
func TestRunRefusesAnOpenSocketDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	err := Run(t.Context(), Config{
		GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0",
		SocketPath:    filepath.Join(dir, "dy.sock"),
		Authenticator: grpctransport.LocalOwner{},
		Ready:         func(Addrs) { t.Error("Run became ready with an open socket directory") },
	})
	if !errors.Is(err, local.ErrUnsafeDir) {
		t.Errorf("Run = %v, want local.ErrUnsafeDir", err)
	}
}

// The MCP tools sign answers with the key the sessions are given.
func TestAgentSessionsGiveTheToolsTheSigningKey(t *testing.T) {
	seed := make([]byte, 32)
	signer, err := blockeranswer.NewSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	if got := (AgentSessions{Signer: signer}).mcpOptions("test", nil).Signer; got != signer {
		t.Errorf("mcpOptions().Signer = %v, want %v", got, signer)
	}
}

// TestAdminBackend checks which admin services a broker has: none without
// a log, all but the blockers' without keys, and all with both.
func TestAdminBackend(t *testing.T) {
	none, err := AgentSessions{}.adminBackend(nil, nil)
	if err != nil || none.Customers != nil || none.Sessions != nil || none.Blockers != nil || none.Delegations != nil ||
		none.Rules != nil || none.Learned != nil {
		t.Errorf("with no log: %+v, %v, want no services", none, err)
	}
	store := memory.New()
	noKeys, err := AgentSessions{Store: store}.adminBackend([]eventlog.CustomerID{"local"}, nil)
	if err != nil || noKeys.Customers == nil || noKeys.Sessions == nil || noKeys.Delegations == nil ||
		noKeys.Learned == nil || noKeys.Blockers != nil || noKeys.Rules != nil {
		t.Errorf("with no keys: %+v, %v, want every service but the blockers' and the rules'", noKeys, err)
	}
	all, err := AgentSessions{Store: store, Keys: testKeys(t)}.adminBackend([]eventlog.CustomerID{"local"}, nil)
	if err != nil || all.Blockers == nil || all.Rules == nil {
		t.Errorf("with keys: %+v, %v, want the blockers' service too", all, err)
	}
	if _, err := (AgentSessions{Store: store}).adminBackend([]eventlog.CustomerID{customer.Registry}, nil); err == nil {
		t.Error("the registry's log was taken as a configured customer")
	}
}

// TestBoardServices checks the board reads the admin calls' services, and
// the log for its timeline: none without a log, and the same with one.
func TestBoardServices(t *testing.T) {
	none := boardOf(grpctransport.Backend{}, AgentSessions{}, nil)
	if none.Customers != nil || none.Sessions != nil || none.Blockers != nil || none.Events != nil || none.Resources != nil ||
		none.Leases != nil || none.Rules != nil || none.Notes != nil {
		t.Errorf("with no log: %+v, want no services", none)
	}
	store := memory.New()
	keys := testKeys(t)
	backend, err := AgentSessions{Store: store, Keys: keys}.adminBackend([]eventlog.CustomerID{"local"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend.FreshSignIn = time.Hour
	without, err := AgentSessions{Store: store}.adminBackend([]eventlog.CustomerID{"local"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if noKeys := boardOf(without, AgentSessions{Store: store}, nil); noKeys.Rules != nil || noKeys.Notes != nil {
		t.Errorf("with no keys: %+v, want no rules and no notes", noKeys)
	}
	all := boardOf(backend, AgentSessions{Store: store, Keys: keys}, nil)
	if all.Customers != backend.Customers || all.Sessions != backend.Sessions || all.Blockers != backend.Blockers ||
		all.Events != store || all.FreshSignIn != time.Hour || all.Resources == nil || all.Leases == nil ||
		all.Rules == nil || all.Rules != backend.Rules || all.Learned == nil || all.Learned != backend.Learned || all.Notes == nil {
		t.Errorf("with a log and keys: %+v, want the admin calls' services, the log, the machines and the leases", all)
	}
}

func testKeys(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

func TestRegisteredIn(t *testing.T) {
	registered := registeredIn([]config.Agent{{Name: "build-bot", Customer: "acme"}, {Name: "lead-bot", Customer: "globex"}})
	for _, tc := range []struct {
		c    eventlog.CustomerID
		name string
		want bool
	}{
		{"acme", "build-bot", true}, {"globex", "lead-bot", true}, {"acme", "lead-bot", false}, {"acme", "stray", false},
	} {
		if got := registered(tc.c, tc.name); got != tc.want {
			t.Errorf("registered(%s, %s) = %v, want %v", tc.c, tc.name, got, tc.want)
		}
	}
}
