package cli

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeVault unwraps the wrap "s.wrap" once, to a login.
func fakeVault(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	used := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/sys/wrapping/unwrap" ||
			r.Header.Get("X-Vault-Token") != "s.wrap" || used {
			http.Error(w, `{"errors":["wrapping token is not valid or does not exist"]}`, http.StatusBadRequest)
			return
		}
		used = true
		_, _ = w.Write([]byte(`{"data":{"username":"v-step-1","password":"pw-of-the-step","ttl":3600}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The wrap is traded at the vault for the key's text fields, once.
func TestUnwrapKey(t *testing.T) {
	vault := fakeVault(t)
	got, err := unwrapKey(t.Context(), vault.URL, "s.wrap")
	if err != nil || len(got) != 2 || got["username"] != "v-step-1" || got["password"] != "pw-of-the-step" {
		t.Fatalf("unwrapped %v, %v", got, err)
	}
	if _, err := unwrapKey(t.Context(), vault.URL, "s.wrap"); err == nil || strings.Contains(err.Error(), "pw-of-the-step") {
		t.Errorf("a second unwrap: %v", err)
	}
}

// A vault the broker names at a plain http address that is not loopback
// is refused before the wrap is sent.
func TestUnwrapKeyRefusesPlainHTTP(t *testing.T) {
	for _, addr := range []string{"http://bao.example.com:8200", "ftp://bao", "not a url"} {
		if _, err := unwrapKey(t.Context(), addr, "s.wrap"); err == nil || !strings.Contains(err.Error(), "not https") {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

// keyEnv replaces variables of the same name, and refuses a bad name.
func TestKeyEnv(t *testing.T) {
	got, err := keyEnv([]string{"PATH=/bin", "DISPATCHYARD_KEY_API_KEY=old"}, map[string]string{"api-key": "new"}, nil)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"DISPATCHYARD_KEY_API_KEY=new", "PATH=/bin"}) {
		t.Errorf("default names: %v, %v", got, err)
	}
	for _, bad := range []string{"1X=api-key", "X", "X Y=api-key", "=api-key", "PATH=api-key",
		"LD_PRELOAD=api-key", "dyld_insert_libraries=api-key"} {
		if _, err := keyEnv(nil, map[string]string{"api-key": "k"}, []string{bad}); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	// Another key's variables never reach the step.
	got, err = keyEnv([]string{"DISPATCHYARD_KEY_OTHER=x", "HOME=/h"}, map[string]string{"api_key": "k"},
		[]string{"OPENAI_API_KEY=api_key"})
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"HOME=/h", "OPENAI_API_KEY=k"}) {
		t.Errorf("named: %v, %v", got, err)
	}
	// Two fields that would get one name are refused, not one picked.
	if _, err := keyEnv(nil, map[string]string{"api-key": "a", "api_key": "b"}, nil); err == nil {
		t.Error("two fields with one name were taken")
	}
}
