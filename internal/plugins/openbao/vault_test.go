package openbao

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
)

// fakeBao answers as OpenBao does, and records each call.
type fakeBao struct {
	mu        sync.Mutex
	calls     []string
	wrapErr   bool
	revokeErr bool
}

func (f *fakeBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" wrap="+r.Header.Get("X-Vault-Wrap-TTL")+" "+string(body))
	f.mu.Unlock()
	if r.Header.Get("X-Vault-Token") != "plugin-token" {
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/openai/creds/step", "GET /v1/openai-acme/creds/step":
		_, _ = io.WriteString(w, `{"lease_id":"openai/creds/step/L1","lease_duration":900,"data":{"api_key":"sk-the-key"}}`)
	case "GET /v1/static/creds/forever":
		_, _ = io.WriteString(w, `{"lease_id":"","lease_duration":0,"data":{"api_key":"sk-forever"}}`)
	case "POST /v1/sys/wrapping/wrap":
		if f.wrapErr {
			http.Error(w, `{"errors":["wrapping is off"]}`, http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"wrap_info":{"token":"s.wrapped"}}`)
	case "PUT /v1/sys/leases/revoke/openai/creds/step/L1":
		if f.revokeErr {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "GET /v1/secret/data/dispatchyard/postgres_password":
		_, _ = io.WriteString(w, `{"data":{"data":{"value":"pg-pass"}}}`)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeBao) log() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func configured(t *testing.T, f *fakeBao) *Vault {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	v := New()
	accounts, _ := json.Marshal(map[string]string{"openai": "openai/creds/step", "static": "static/creds/forever",
		"acme/openai": "openai-acme/creds/step", "globex/pg": "pg/creds/step"})
	_, err := v.Configure(t.Context(), &pluginv1.ConfigureRequest{Grants: []*pluginv1.Grant{
		{Need: "address", Value: srv.URL}, {Need: "token", Value: "plugin-token"},
		{Need: "accounts", Value: string(accounts)}, {Need: "secrets", Value: "secret/dispatchyard"},
		{Need: "keys_through_broker", Value: "yes"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func code(err error) codes.Code { return status.Code(err) }

// The key leaves the plugin wrapped: what it returns is the wrap's token
// and the key's id, never the key.
func TestIssueKeyWrapsTheKey(t *testing.T) {
	f := &fakeBao{}
	v := configured(t, f)
	r, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{LeaseId: "l1", Account: "openai", UnwrapWithinSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if r.GetWrapped() != "s.wrapped" || r.GetKeyId() != "openai/creds/step/L1" || r.GetExpiresAt() == nil {
		t.Fatalf("IssueKey = %v", r)
	}
	if strings.Contains(r.String(), "sk-the-key") {
		t.Errorf("the answer holds the key: %v", r)
	}
	if !strings.Contains(f.log(), `POST /v1/sys/wrapping/wrap wrap=60s {"api_key":"sk-the-key"}`) {
		t.Errorf("the key was not wrapped for 60s:\n%s", f.log())
	}
}

// Each customer's account has its own engine, and one with none of its own
// has the engine every customer shares.
func TestIssueKeyIsRefusedUnlessGranted(t *testing.T) {
	for _, grant := range []string{"", "no"} {
		f := &fakeBao{}
		v := configured(t, f)
		cfg, err := configure(map[string]string{"address": v.cfg.bao.base.String(), "token": "plugin-token",
			"accounts": `{"openai":"openai/creds/step"}`, "secrets": "secret/dispatchyard", "keys_through_broker": grant})
		if err != nil {
			t.Fatal(err)
		}
		v.cfg = cfg
		if _, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "openai"}); code(err) != codes.PermissionDenied || f.log() != "" {
			t.Errorf("granted %q: %v, and OpenBao was asked %q; want PermissionDenied and nothing", grant, err, f.log())
		}
		if _, err := v.RevokeKey(t.Context(), &vaultv1.RevokeKeyRequest{KeyId: "openai/creds/step/L1"}); err != nil {
			t.Errorf("granted %q: a step's own key is not revoked: %v", grant, err)
		}
	}
}

func TestIssueKeyUsesTheCustomersEngine(t *testing.T) {
	f := &fakeBao{}
	v := configured(t, f)
	for customer, path := range map[string]string{"acme": "openai-acme/creds/step", "globex": "openai/creds/step", "": "openai/creds/step"} {
		before := len(f.log())
		if _, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Customer: customer, Account: "openai"}); err != nil {
			t.Errorf("customer %q: %v", customer, err)
		}
		if !strings.Contains(f.log()[before:], "GET /v1/"+path) {
			t.Errorf("customer %q: %s was not read:\n%s", customer, path, f.log()[before:])
		}
	}
}

func TestIssueKeyRefuses(t *testing.T) {
	f := &fakeBao{}
	v := configured(t, f)
	for name, c := range map[string]struct {
		req  *vaultv1.IssueKeyRequest
		want codes.Code
	}{
		"another customer's account":                {&vaultv1.IssueKeyRequest{Customer: "acme", Account: "pg"}, codes.NotFound},
		"a customer's account from an older broker": {&vaultv1.IssueKeyRequest{Account: "pg"}, codes.NotFound},
		"an account that spells another customer":   {&vaultv1.IssueKeyRequest{Customer: "acme", Account: "globex/pg"}, codes.NotFound},
		"an unknown account":                        {&vaultv1.IssueKeyRequest{Account: "anthropic"}, codes.NotFound},
		"a key that never expires":                  {&vaultv1.IssueKeyRequest{Account: "static"}, codes.FailedPrecondition},
		"too long to unwrap":                        {&vaultv1.IssueKeyRequest{Account: "openai", UnwrapWithinSeconds: 7200}, codes.InvalidArgument},
	} {
		if _, err := v.IssueKey(t.Context(), c.req); code(err) != c.want {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := New().IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "openai"}); code(err) != codes.FailedPrecondition {
		t.Errorf("before Configure: %v, want FailedPrecondition", err)
	}
}

// A key that cannot be wrapped is revoked at once.
func TestIssueKeyRevokesAKeyItCannotWrap(t *testing.T) {
	f := &fakeBao{wrapErr: true}
	v := configured(t, f)
	if _, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "openai"}); code(err) != codes.Unavailable {
		t.Fatalf("IssueKey = %v, want Unavailable", err)
	}
	if !strings.Contains(f.log(), `PUT /v1/sys/leases/revoke/openai/creds/step/L1`) {
		t.Errorf("the key was not revoked:\n%s", f.log())
	}
}

// A key that can be neither wrapped nor revoked is named in the error, so
// the broker's log says which key lives on until it expires.
func TestIssueKeyNamesAKeyItCouldNotRevoke(t *testing.T) {
	f := &fakeBao{wrapErr: true, revokeErr: true}
	v := configured(t, f)
	_, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "openai"})
	if code(err) != codes.Unavailable || !strings.Contains(err.Error(), "revoking key openai/creds/step/L1 failed") {
		t.Errorf("IssueKey = %v, want it to name the key it could not revoke", err)
	}
	if strings.Contains(err.Error(), "sk-the-key") || strings.Contains(err.Error(), "s.wrapped") {
		t.Errorf("the error carries the key: %v", err)
	}
}

// RevokeKey revokes keys of the accounts' engines and nothing else.
func TestRevokeKeyRevokesOnlyKeys(t *testing.T) {
	f := &fakeBao{}
	v := configured(t, f)
	if _, err := v.RevokeKey(t.Context(), &vaultv1.RevokeKeyRequest{KeyId: "openai/creds/step/L1"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"auth/token/create/x", "sys/leases/x", "openai/creds/step", "openai/creds/step/../../sys/x", ""} {
		if _, err := v.RevokeKey(t.Context(), &vaultv1.RevokeKeyRequest{KeyId: id}); code(err) != codes.InvalidArgument {
			t.Errorf("RevokeKey(%q) = %v, want InvalidArgument", id, err)
		}
	}
	// A key the broker says is one account's is not another's.
	for _, c := range []struct {
		customer, account string
		want              codes.Code
	}{
		{"globex", "openai", codes.OK},
		{"acme", "openai", codes.InvalidArgument}, // acme's is an engine of its own
		{"globex", "no-such-account", codes.InvalidArgument},
	} {
		r := &vaultv1.RevokeKeyRequest{KeyId: "openai/creds/step/L1", Customer: c.customer, Account: c.account}
		if _, err := v.RevokeKey(t.Context(), r); code(err) != c.want {
			t.Errorf("RevokeKey as %s's %s = %v, want %v", c.customer, c.account, err, c.want)
		}
	}
}

func TestReadSecret(t *testing.T) {
	v := configured(t, &fakeBao{})
	r, err := v.ReadSecret(t.Context(), &vaultv1.ReadSecretRequest{Name: "postgres_password"})
	if err != nil || r.GetValue() != "pg-pass" {
		t.Fatalf("ReadSecret = %v, %v", r, err)
	}
	if _, err := v.ReadSecret(t.Context(), &vaultv1.ReadSecretRequest{Name: "../sys"}); code(err) != codes.InvalidArgument {
		t.Errorf("a path for a name: %v, want InvalidArgument", err)
	}
	if _, err := v.ReadSecret(t.Context(), &vaultv1.ReadSecretRequest{Name: "missing"}); code(err) != codes.Unavailable {
		t.Errorf("a missing secret: %v, want Unavailable", err)
	}
}

func TestConfigureRefuses(t *testing.T) {
	good := map[string]string{"address": "https://bao.example.com:8200", "token": "t",
		"accounts": `{"openai":"openai/creds/step"}`, "secrets": "secret/dispatchyard"}
	if _, err := configure(good); err != nil {
		t.Fatalf("configure(good) = %v", err)
	}
	for name, change := range map[string]func(map[string]string){
		"http off loopback":                func(g map[string]string) { g["address"] = "http://bao.example.com:8200" },
		"a path in address":                func(g map[string]string) { g["address"] = "https://bao.example.com/v1" },
		"no token":                         func(g map[string]string) { g["token"] = "" },
		"accounts not JSON":                func(g map[string]string) { g["accounts"] = "openai" },
		"an engine under sys":              func(g map[string]string) { g["accounts"] = `{"openai":"sys/wrapping/unwrap"}` },
		"an engine with ..":                func(g map[string]string) { g["accounts"] = `{"openai":"openai/../sys/x"}` },
		"an account's name":                func(g map[string]string) { g["accounts"] = `{"Open AI":"openai/creds/step"}` },
		"an account of no one":             func(g map[string]string) { g["accounts"] = `{"/openai":"openai/creds/step"}` },
		"keys through the broker, perhaps": func(g map[string]string) { g["keys_through_broker"] = "true" },
		"secrets with no path":             func(g map[string]string) { g["secrets"] = "secret" },
	} {
		g := map[string]string{}
		for k, v := range good {
			g[k] = v
		}
		change(g)
		if _, err := configure(g); err == nil {
			t.Errorf("%s: configured", name)
		}
	}
	g := map[string]string{"address": "http://127.0.0.1:8200", "token": "t", "accounts": "{}", "secrets": "secret/dy"}
	if _, err := configure(g); err != nil {
		t.Errorf("http on loopback: %v", err)
	}
}
