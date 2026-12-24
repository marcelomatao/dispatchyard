package cli

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// loginVault is a vault that a step signs in to itself, with the token
// "jwt-for-the-vault". It counts the sign-ins that were given up.
type loginVault struct {
	givenUp atomic.Int32
}

func (v *loginVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	signedIn := r.Header.Get("X-Vault-Token") == "s.step"
	switch r.Method + " " + r.URL.Path {
	case "POST /v1/auth/jwt/login":
		var in struct{ Role, JWT string }
		if json.NewDecoder(r.Body).Decode(&in) == nil && in.Role == "dispatchyard-step" && in.JWT == "jwt-for-the-vault" {
			_, _ = w.Write([]byte(`{"auth":{"client_token":"s.step"}}`))
			return
		}
	case "GET /v1/openai/creds/step":
		if signedIn {
			_, _ = w.Write([]byte(`{"lease_id":"openai/creds/step/k1","lease_duration":3600,"data":{"api_key":"sk-of-the-step"}}`))
			return
		}
	case "GET /v1/openai/creds/forever":
		if signedIn {
			_, _ = w.Write([]byte(`{"lease_id":"","lease_duration":0,"data":{"api_key":"sk-of-the-step"}}`))
			return
		}
	case "POST /v1/auth/token/revoke-self":
		if signedIn {
			v.givenUp.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
}

// A step gets its key from the vault itself, signed in as its agent, and
// tells the broker the key's id alone. When its lease does not start, or
// the key is no good, the sign-in and its key are given up and nothing
// runs.
func TestExecGetsItsKeyFromTheVaultItself(t *testing.T) {
	v := &loginVault{}
	srv := httptest.NewServer(v)
	t.Cleanup(srv.Close)
	broker := httptest.NewTLSServer(brokerHandler("", "agent-token"))
	t.Cleanup(broker.Close)
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tok, vtok := file("token", "agent-token\n"), file("vault-token", "jwt-for-the-vault\n")
	ca := file("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: broker.Certificate().Raw})))
	run := func(lease string, more ...string) (string, int) {
		args := append([]string{"--lease", lease, "--broker", broker.URL, "--token-file", tok, "--ca-file", ca}, more...)
		return execInAProcess(t, append(args, "--", "env")...)
	}
	own := []string{"--vault", srv.URL, "--vault-key", "openai/creds/step", "--vault-token-file", vtok}

	out, code := run("lse_own", append(own, "--key-env", "OPENAI_API_KEY=api_key")...)
	if code != 0 || !strings.Contains(out, "OPENAI_API_KEY=sk-of-the-step\n") || strings.Contains(out, "s.step") || v.givenUp.Load() != 0 {
		t.Fatalf("exec: exit %d, %d sign-ins given up:\n%s", code, v.givenUp.Load(), out)
	}
	for _, c := range []struct {
		name, lease string
		args        []string
		givenUp     int32
	}{
		{"a lease that does not start", "lse_other", own, 1},
		{"a field the key lacks", "lse_own", append(own, "--key-env", "X=password"), 1},
		{"a key that never expires", "lse_own", append(own, "--vault-key", "openai/creds/forever"), 1},
		{"the broker's own token", "lse_own", append(own, "--vault-token-file", tok), 0},
		{"a path out of the engine", "lse_own", append(own, "--vault-key", "openai/../sys/x"), 0},
		{"no path", "lse_own", append(own, "--vault-key", ""), 0},
		{"a role that is not there", "lse_own", append(own, "--vault-role", "root"), 0},
		{"a vault on plain http", "lse_own", append(own, "--vault", "http://bao.example.com:8200"), 0},
	} {
		was := v.givenUp.Load()
		out, code := run(c.lease, c.args...)
		if code != 1 || strings.Contains(out, "sk-of-the-step") || v.givenUp.Load()-was != c.givenUp {
			t.Errorf("%s: exit %d, %d sign-ins given up, want 1 and %d:\n%s", c.name, code, v.givenUp.Load()-was, c.givenUp, out)
		}
	}
}
