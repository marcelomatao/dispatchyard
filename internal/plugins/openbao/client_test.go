package openbao

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewClientAddress(t *testing.T) {
	for _, ok := range []string{"https://bao.example.com:8200", "https://bao.example.com/", "http://127.0.0.1:8200", "http://localhost:8200", "http://[::1]:8200"} {
		if _, err := newClient(ok, "t"); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://bao.example.com:8200", "https://bao.example.com/v1", "https://u:p@bao.example.com",
		"https://bao.example.com?x=1", "bao.example.com:8200", ""} {
		if _, err := newClient(bad, "t"); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	if _, err := newClient("https://bao.example.com", ""); err == nil {
		t.Error("an empty token: accepted")
	}
}

// The client sends its token, follows no redirect, which could carry the
// token elsewhere, and reports OpenBao's errors.
func TestClientDo(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a redirect was followed, with token %q", r.Header.Get("X-Vault-Token"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ok":
			if r.Header.Get("X-Vault-Token") != "t" || r.Header.Get("X-Vault-Request") != "true" {
				t.Errorf("headers %v", r.Header)
			}
			_, _ = w.Write([]byte(`{"a":1}`))
		case "/v1/moved":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		default:
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		}
	}))
	defer srv.Close()
	c, err := newClient(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ A int }
	if err := c.do(t.Context(), "GET", "ok", "", nil, &out); err != nil || out.A != 1 {
		t.Fatalf("do = %v, %+v", err, out)
	}
	if err := c.do(t.Context(), "GET", "moved", "", nil, nil); !errors.Is(err, ErrRefused) {
		t.Errorf("a redirect: %v, want ErrRefused", err)
	}
	err = c.do(t.Context(), "GET", "denied", "", nil, nil)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("an error: %v, want ErrRefused with OpenBao's reason", err)
	}
}
