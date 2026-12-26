package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/modelkey"
)

// fakeStarter starts lse_ok for agent local, with a wrap, and gives the
// error named by any other id.
type fakeStarter struct {
	got lease.Holder
	key *lease.Key
}

func (f *fakeStarter) Start(_ context.Context, h lease.Holder, id string, own *lease.Key) (modelkey.Started, error) {
	f.got, f.key = h, own
	switch id {
	case "lse_ok":
		return modelkey.Started{
			Lease:   lease.Lease{ID: id, State: lease.Running, Account: "openai", Model: "gpt-x"},
			Wrapped: "s.wrap", VaultAddress: "https://bao.example.com:8200",
		}, nil
	case "lse_other":
		return modelkey.Started{}, lease.ErrNoLease
	case "lse_started":
		return modelkey.Started{}, fmt.Errorf("%w: lease lse_started is running, not granted", lease.ErrMove)
	case "lse_orphan":
		return modelkey.Started{}, &modelkey.UnrevokedError{KeyID: "openai/creds/k1",
			Start:  fmt.Errorf("%w: lease lse_orphan is released, not granted", lease.ErrMove),
			Revoke: errors.New("PUT https://bao.internal:8200/v1/sys/leases/revoke: sealed")}
	case "lse_machine":
		return modelkey.Started{}, fmt.Errorf("%w: lease lse_machine holds machine builder-1", lease.ErrHoldsMachine)
	case "lse_sealed":
		return modelkey.Started{}, fmt.Errorf("%w: sealed", modelkey.ErrVault)
	}
	return modelkey.Started{}, fmt.Errorf("broken store at secret-path")
}

func startOnSocket(t *testing.T, h http.Handler, body string, peer *local.Peer) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if peer != nil {
		ctx = context.WithValue(ctx, peerKey{}, *peer)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+LeaseStartPath, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The socket's owner starts a model call's lease and gets the wrap, for
// the local agent; every refusal says why and echoes nothing else.
func TestLeaseStartOnTheSocket(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	starter := &fakeStarter{}
	h := NewSocketServer(s, SocketOptions{Starter: starter}).Handler
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 7} //nolint:gosec // a uid fits in 32 bits
	rec := startOnSocket(t, h, `{"lease_id":"lse_ok"}`, &me)
	var got LeaseStarted
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	want := LeaseStarted{LeaseID: "lse_ok", State: "running", Account: "openai", Model: "gpt-x", Wrapped: "s.wrap",
		VaultAddress: "https://bao.example.com:8200"}
	if got != want || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("answer %+v, cache %q; want %+v, no-store", got, rec.Header().Get("Cache-Control"), want)
	}
	if starter.got.Agent != LocalAgent || starter.got.Customer != LocalCustomer {
		t.Errorf("started for %+v, want the local agent", starter.got)
	}
	if starter.key != nil {
		t.Errorf("a start that names no key gave %+v", starter.key)
	}
	rec = startOnSocket(t, h, `{"lease_id":"lse_ok","key_id":"openai/creds/step/k1","key_expires_at":"2026-12-24T10:00:00Z"}`, &me)
	if rec.Code != http.StatusOK || starter.key == nil || starter.key.ID != "openai/creds/step/k1" ||
		!starter.key.ExpiresAt.Equal(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("a step's own key: %d %s, gave %+v", rec.Code, rec.Body, starter.key)
	}
	for body, code := range map[string]int{
		`{"lease_id":"lse_ok","key_id":"openai/creds/step/k1"}`:                               http.StatusBadRequest,
		`{"lease_id":"lse_ok","key_id":"a/../sys/x","key_expires_at":"2026-12-24T10:00:00Z"}`: http.StatusBadRequest,
		`{"lease_id":"lse_ok","key_expires_at":"2026-12-24T10:00:00Z"}`:                       http.StatusBadRequest,
		`{"lease_id":"lse_other"}`:                                                            http.StatusNotFound,
		`{"lease_id":"lse_started"}`:                                                          http.StatusConflict,
		`{"lease_id":"lse_orphan"}`:                                                           http.StatusConflict,
		`{"lease_id":"lse_sealed"}`:                                                           http.StatusServiceUnavailable,
		`{"lease_id":"lse_broken"}`:                                                           http.StatusInternalServerError,
		`{"lease_id":"a b"}`:                                                                  http.StatusBadRequest,
		`{"lease_id":"lse_ok","x":1}`:                                                         http.StatusBadRequest,
		`not json`:                                                                            http.StatusBadRequest,
	} {
		rec := startOnSocket(t, h, body, &me)
		if rec.Code != code || strings.Contains(rec.Body.String(), "secret-path") || strings.Contains(rec.Body.String(), "sealed") ||
			strings.Contains(rec.Body.String(), "bao.internal") {
			t.Errorf("%s: %d %q, want %d and nothing from the error", body, rec.Code, rec.Body, code)
		}
	}
	other := local.Peer{UID: uint32(os.Geteuid()) + 1, PID: 2} //nolint:gosec // a uid fits in 32 bits
	if rec := startOnSocket(t, h, `{"lease_id":"lse_ok"}`, &other); rec.Code != http.StatusForbidden {
		t.Errorf("another user: %d, want 403", rec.Code)
	}
}

// Without a Starter the socket serves no start.
func TestLeaseStartNeedsAStarter(t *testing.T) {
	h := newSocketHandler(t)
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 7} //nolint:gosec // a uid fits in 32 bits
	if rec := startOnSocket(t, h, `{"lease_id":"lse_ok"}`, &me); rec.Code != http.StatusNotFound {
		t.Errorf("start with no Starter: %d, want 404", rec.Code)
	}
}
