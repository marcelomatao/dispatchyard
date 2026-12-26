package cli

import (
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// fakeBroker answers a start of lease lse_ok with a wrap and vault, on
// a unix socket, and refuses any other lease.
func fakeBroker(t *testing.T, vault string) string {
	t.Helper()
	// A short folder: macOS allows only 104 bytes in a socket's path, and
	// its temporary folder is long.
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
	srv := &http.Server{Handler: brokerHandler(vault, ""), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return path
}

func brokerHandler(vault, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in mcptransport.LeaseStartRequest
		if r.URL.Path != mcptransport.LeaseStartPath || json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		switch in.LeaseID {
		case "lse_own":
			// The step has its key: the broker is told its id alone.
			if in.KeyID != "openai/creds/step/k1" || time.Until(in.KeyExpiresAt) < 50*time.Minute {
				http.Error(w, "bad key", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(mcptransport.LeaseStarted{LeaseID: in.LeaseID, State: "running", Account: "openai"})
		case "lse_ok":
			_ = json.NewEncoder(w).Encode(mcptransport.LeaseStarted{LeaseID: in.LeaseID, State: "running",
				Account: "pg", Wrapped: "s.wrap", VaultAddress: vault})
		case "lse_nokey":
			_ = json.NewEncoder(w).Encode(mcptransport.LeaseStarted{LeaseID: in.LeaseID, State: "running", Account: "pg", Model: "claude-x-1"})
		case "lse_oddmodel":
			_ = json.NewEncoder(w).Encode(mcptransport.LeaseStarted{LeaseID: in.LeaseID, State: "running", Account: "pg", Model: "a b\nPATH=/tmp"})
		default:
			http.Error(w, "no lease "+in.LeaseID+" of this agent", http.StatusNotFound)
		}
	})
}

// A model call's step runs with its key in its environment, which only
// this process and the step saw.
func TestExecPutsAModelCallsKeyInItsEnvironment(t *testing.T) {
	vault := fakeVault(t)
	socket := fakeBroker(t, vault.URL)
	out, code := execInAProcess(t, "--lease", "lse_ok", "--broker-socket", socket, "--", "env")
	if code != 0 || !strings.Contains(out, "DISPATCHYARD_KEY_USERNAME=v-step-1\n") ||
		!strings.Contains(out, "DISPATCHYARD_KEY_PASSWORD=pw-of-the-step\n") || strings.Contains(out, "DISPATCHYARD_KEY_TTL") {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
	// The wrap is single-use: a second start of the same step gets no key.
	out, code = execInAProcess(t, "--lease", "lse_ok", "--broker-socket", socket, "--", "env")
	if code != 1 || !strings.Contains(out, "running with no key") || strings.Contains(out, "pw-of-the-step") {
		t.Errorf("a used wrap: exit %d:\n%s", code, out)
	}
}

// The step finds the model that the broker chose, in place of any that this
// process had, and no name that is not a model's.
func TestExecGivesTheStepTheBrokersModel(t *testing.T) {
	t.Setenv("DISPATCHYARD_MODEL", "another-calls")
	socket := fakeBroker(t, "")
	for id, want := range map[string]string{"lse_nokey": "DISPATCHYARD_MODEL=claude-x-1\n", "lse_oddmodel": ""} {
		out, code := execInAProcess(t, "--lease", id, "--broker-socket", socket, "--", "env")
		if code != 0 || strings.Count(out, "DISPATCHYARD_MODEL=") != strings.Count(want, "=") || !strings.Contains(out, want) || strings.Contains(out, "PATH=/tmp\n") {
			t.Errorf("%s: exit %d:\n%s", id, code, out)
		}
	}
}

// --key-env names the variables, and only those are set.
func TestExecNamesTheKeysVariables(t *testing.T) {
	socket := fakeBroker(t, fakeVault(t).URL)
	out, code := execInAProcess(t, "--lease", "lse_ok", "--broker-socket", socket,
		"--key-env", "PGUSER=username", "--key-env", "PGPASSWORD=password", "--", "env")
	if code != 0 || !strings.Contains(out, "PGUSER=v-step-1\n") || !strings.Contains(out, "PGPASSWORD=pw-of-the-step\n") ||
		strings.Contains(out, "DISPATCHYARD_KEY_") {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
}

// With no vault the step runs with no key; a refused start runs nothing.
func TestExecModelCallRefusals(t *testing.T) {
	socket := fakeBroker(t, fakeVault(t).URL)
	if out, code := execInAProcess(t, "--lease", "lse_nokey", "--broker-socket", socket, "--", "env"); code != 0 ||
		strings.Contains(out, "DISPATCHYARD_KEY_") {
		t.Errorf("no vault: exit %d:\n%s", code, out)
	}
	for name, args := range map[string][]string{
		"another lease":           {"--lease", "lse_other", "--broker-socket", socket},
		"no key for --key-env":    {"--lease", "lse_nokey", "--broker-socket", socket, "--key-env", "X=password"},
		"a field the key lacks":   {"--lease", "lse_ok", "--broker-socket", socket, "--key-env", "X=api_key"},
		"both brokers":            {"--lease", "lse_ok", "--broker-socket", socket, "--broker", "https://b.example"},
		"--key-env for a machine": {"--lease", "lse_ok", "--key-env", "X=password"},
		"an http broker":          {"--lease", "lse_ok", "--broker", "http://b.example", "--token-file", "/dev/null"},
		"no token file":           {"--lease", "lse_ok", "--broker", "https://b.example"},
	} {
		out, code := execInAProcess(t, append(args, "--", "/bin/sh", "-c", "echo the-step-ran")...)
		if code != 1 || strings.Contains(out, "the-step-ran") || strings.Contains(out, "pw-of-the-step") {
			t.Errorf("%s: exit %d:\n%s", name, code, out)
		}
	}
}

// A cluster's broker is called over TLS with the agent's token from its
// file, trusting the CA in --ca-file.
func TestExecStartsAtAClustersBroker(t *testing.T) {
	vault := fakeVault(t)
	srv := httptest.NewTLSServer(brokerHandler(vault.URL, "agent-token"))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("agent-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := execInAProcess(t, "--lease", "lse_ok", "--broker", srv.URL, "--token-file", tok, "--ca-file", ca, "--key-from-broker", "--", "env")
	if code != 0 || !strings.Contains(out, "DISPATCHYARD_KEY_PASSWORD=pw-of-the-step\n") || strings.Contains(out, "agent-token") {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
	// It takes the broker's key only when it is told to.
	out, code = execInAProcess(t, "--lease", "lse_ok", "--broker", srv.URL, "--token-file", tok, "--ca-file", ca, "--", "env")
	if code != 1 || !strings.Contains(out, "--key-from-broker") || strings.Contains(out, "pw-of-the-step") {
		t.Errorf("exec with no --key-from-broker: exit %d:\n%s", code, out)
	}
}
