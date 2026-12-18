package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
)

// clusterSettings writes a cluster settings file whose provider is at
// issuer, and a private client secret file, and returns the settings path.
func clusterSettings(t *testing.T, issuer string) string {
	t.Helper()
	dir := t.TempDir()
	secret := filepath.Join(dir, "client-secret")
	if err := os.WriteFile(secret, []byte("test-secret-xyzzy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roles := filepath.Join(dir, "roles.json")
	if err := os.WriteFile(roles, []byte(`{"groups": [{"group": "dy-viewers", "roles": ["viewer"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agents, []byte(`{"agents": [{"name": "build-bot",
		"issuer": "https://auth.example.test", "client_id": "build-bot",
		"owner": "ops", "customer": "acme"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The operator's checkpoint key, as dispatchyard keys checkpoint makes it.
	if _, err := checkpoint.GenerateKey(dir, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "dispatchyard.json")
	body := `{
		"mode": "cluster",
		"postgres_dsn": "postgres://dispatchyard@db.example.invalid/dispatchyard",
		"listen": "127.0.0.1:0",
		"tls_cert_file": "` + filepath.Join(dir, "tls.crt") + `",
		"tls_key_file": "` + filepath.Join(dir, "tls.key") + `",
		"oidc_issuer": "` + issuer + `",
		"oidc_client_id": "dispatchyard",
		"oidc_client_secret_file": "` + secret + `",
		"public_url": "https://dy.example.test",
		"roles_file": "` + roles + `",
		"mcp_resource": "https://dy.example.test/mcp",
		"agent_auth_servers": "https://auth.example.test",
		"agents_file": "` + agents + `",
		"postgres_schema": "dispatchyard",
		"master_key_file": "` + filepath.Join(dir, "master.key") + `",
		"answer_key_file": "` + filepath.Join(dir, "answer.key") + `",
		"keys_dir": "` + filepath.Join(dir, "keys") + `",
		"checkpoint_key_file": "` + filepath.Join(dir, "checkpoint.key") + `",
		"checkpoint_dir": "` + filepath.Join(dir, "checkpoints") + `"
	}`
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestRunServerHelpListsConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "-config") {
		t.Errorf("server help does not list -config:\n%s", stderr.String())
	}
}

// Settings that are not safe stop the server as a usage error, naming
// every problem, before anything opens.
func TestRunServerRefusesUnsafeSettings(t *testing.T) {
	t.Run("from the environment", func(t *testing.T) {
		t.Setenv("DISPATCHYARD_MODE", "cluster")
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), []string{"server"}, "dev", &stdout, &stderr); code != 2 {
			t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
		}
		for _, want := range []string{"tls_cert_file", "oidc_issuer", "public_url", "mcp_resource"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr does not name %s:\n%s", want, stderr.String())
			}
		}
	})
	t.Run("from a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "dispatchyard.json")
		if err := os.WriteFile(path, []byte(`{"mode": "cluster", "listen": ":8443"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 2 {
			t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "tls_cert_file") {
			t.Errorf("stderr does not name tls_cert_file:\n%s", stderr.String())
		}
	})
}

// In cluster mode the server listens where the settings say; the loopback
// flags are for local mode, and setting one is a usage error.
func TestRunServerClusterRefusesLocalFlags(t *testing.T) {
	path := clusterSettings(t, "https://id.example.test")
	for _, flag := range []string{"--grpc-addr", "--http-addr", "--metrics-addr", "--socket", "--mcp-socket"} {
		t.Run(flag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"server", "--config", path, flag, "127.0.0.1:0"}
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "cluster mode") {
				t.Errorf("stderr does not explain:\n%s", stderr.String())
			}
		})
	}
}

// A cluster that cannot start fails without showing its client secret.
func TestRunServerClusterFailsWithoutShowingTheSecret(t *testing.T) {
	path := clusterSettings(t, "https://127.0.0.1:1")
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "server failed") {
		t.Errorf("stderr does not say the server failed:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), "xyzzy") {
		t.Errorf("stderr shows the client secret:\n%s", stderr.String())
	}
}

// A roles file that names a role that does not exist stops the server as a
// usage error, before anything opens.
func TestRunServerClusterRefusesABadRolesFile(t *testing.T) {
	path := clusterSettings(t, "https://127.0.0.1:1")
	roles := filepath.Join(filepath.Dir(path), "roles.json")
	if err := os.WriteFile(roles, []byte(`{"groups": [{"group": "dy", "roles": ["owner"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), `"owner"`) || strings.Contains(stderr.String(), "server failed") {
		t.Errorf("stderr does not name the unknown role before starting:\n%s", stderr.String())
	}
}

// An agents file that cannot be read stops the server as a usage error
// before anything opens.
func TestRunServerClusterRefusesAMissingAgentsFile(t *testing.T) {
	path := clusterSettings(t, "https://id.example.test")
	if err := os.Remove(filepath.Join(filepath.Dir(path), "agents.json")); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "agents.json") {
		t.Errorf("stderr does not name the agents file:\n%s", stderr.String())
	}
}

// A cluster stops before it serves when it cannot open its keys or its
// log: it never makes a master key in place of a missing one, refuses one
// others may read, and does not show the log's DSN, password and all.
func TestRunServerClusterNeedsItsKeysAndLog(t *testing.T) {
	noKey := func(string) error { return nil }
	openKey := func(path string) error {
		return os.WriteFile(path, bytes.Repeat([]byte{7}, 32), 0o644) //nolint:gosec // the test's point
	}
	for name, tc := range map[string]struct {
		key, answerKey func(path string) error
		dsn            string
		want           string
	}{
		"no master key":             {noKey, writeKey, "", "master.key"},
		"a master key others read":  {openKey, writeKey, "", "chmod 600"},
		"no answer key":             {writeKey, noKey, "", "answer.key"},
		"an answer key others read": {writeKey, openKey, "", "chmod 600"},
		"a DSN that does not parse": {writeKey, writeKey, "postgres://dy:hunter2@db.example.invalid:port/dy",
			"postgres_dsn"},
		"a log that cannot be reached": {writeKey, writeKey,
			"postgres://dy:hunter2@db.example.invalid/dy?connect_timeout=5", "dispatchyard migrate"},
	} {
		t.Run(name, func(t *testing.T) {
			path := clusterSettings(t, "https://127.0.0.1:1")
			key := filepath.Join(filepath.Dir(path), "master.key")
			if err := tc.key(key); err != nil {
				t.Fatal(err)
			}
			answerKey := filepath.Join(filepath.Dir(path), "answer.key")
			if err := tc.answerKey(answerKey); err != nil {
				t.Fatal(err)
			}
			if tc.dsn != "" {
				t.Setenv("DISPATCHYARD_POSTGRES_DSN", tc.dsn)
			}
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "hunter2") {
				t.Errorf("stderr does not name %s, or shows the DSN's password:\n%s", tc.want, stderr.String())
			}
			if _, err := os.Stat(key); name == "no master key" && !os.IsNotExist(err) {
				t.Errorf("the server made a master key: %v", err)
			}
			if _, err := os.Stat(answerKey); name == "no answer key" && !os.IsNotExist(err) {
				t.Errorf("the server made an answer key: %v", err)
			}
		})
	}
}

// writeKey writes a master or answer key, readable by its owner only, at path.
func writeKey(path string) error {
	return os.WriteFile(path, bytes.Repeat([]byte{7}, 32), 0o600)
}
