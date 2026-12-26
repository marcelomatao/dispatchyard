package openbao

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A key is read from an engine with its id and how long it holds, or from a
// key/value store without, and only an engine's is revoked.
func TestKeys(t *testing.T) {
	var revoked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/openai/creds/broker":
			_, _ = w.Write([]byte(`{"lease_id":"openai/creds/broker/abc","lease_duration":600,"data":{"api_key":"k1"}}`))
		case "GET /v1/secret/data/models/openai":
			_, _ = w.Write([]byte(`{"data":{"data":{"value":"k2"},"metadata":{"version":3}}}`))
		case "PUT /v1/sys/leases/revoke/openai/creds/broker/abc":
			revoked = append(revoked, r.URL.Path)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	k, err := NewKeys(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	made, err := k.Read(t.Context(), "openai/creds/broker", "api_key")
	if err != nil || made != (Key{Value: "k1", ID: "openai/creds/broker/abc", Holds: 10 * time.Minute}) {
		t.Errorf("an engine's key = %+v, %v", made, err)
	}
	stored, err := k.Read(t.Context(), "secret/data/models/openai", "value")
	if err != nil || stored != (Key{Value: "k2"}) {
		t.Errorf("a stored key = %+v, %v", stored, err)
	}
	if got, err := k.Read(t.Context(), "openai/creds/broker", "value"); err == nil || got.ID == "" {
		t.Errorf("a key with no such field = %+v, %v; want its id, to revoke it", got, err)
	}
	for _, path := range []string{"sys/raw/x", "auth/token/create", "../x", "secret/data/none", ""} {
		if got, err := k.Read(t.Context(), path, "value"); err == nil {
			t.Errorf("%q gave %+v", path, got)
		}
	}
	for _, key := range []Key{made, stored, {Value: "x", ID: "a b"}} {
		if err := k.Revoke(t.Context(), key); (err != nil) != (key.ID == "a b") {
			t.Errorf("revoke %q: %v", key.ID, err)
		}
	}
	if len(revoked) != 1 {
		t.Errorf("revoked %v", revoked)
	}
	if _, err := NewKeys("http://bao.example.com", "tok"); err == nil {
		t.Error("a vault over plain http was taken")
	}
}
