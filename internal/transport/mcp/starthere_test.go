package mcptransport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// fakeHere starts lse_1 with the token "right", and fails as its error says.
type fakeHere struct{ err error }

func (f fakeHere) StartOn(_ context.Context, c eventlog.CustomerID, machine, id, token string) (lease.Lease, lease.Amounts, error) {
	switch {
	case f.err != nil:
		return lease.Lease{}, lease.Amounts{}, f.err
	case c != "shop" || machine != "laptop" || id != "lse_1":
		return lease.Lease{}, lease.Amounts{}, lease.ErrNoLease
	case token != "right":
		return lease.Lease{}, lease.Amounts{}, lease.ErrStartToken
	}
	return lease.Lease{ID: id, State: lease.Running}, lease.Amounts{MemoryBytes: 64 << 20}, nil
}

func TestStartHere(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		err        error
		code       int
		says       string
	}{
		{name: "a lease here", body: `{"lease_id": "lse_1", "start_token": "right"}`, code: 200, says: `"memory_bytes":67108864`},
		{name: "another token", body: `{"lease_id": "lse_1", "start_token": "wrong"}`, code: 403, says: "start token"},
		{name: "a lease elsewhere", body: `{"lease_id": "lse_2"}`, code: 404, says: "lse_2"},
		{name: "one that runs", body: `{"lease_id": "lse_1"}`, err: lease.ErrMove, code: 409},
		{name: "a failing log", body: `{"lease_id": "lse_1"}`, err: errors.New("disk /var full"), code: 500, says: "internal error"},
		{name: "no lease", body: `{}`, code: 400},
		{name: "an id with a slash", body: `{"lease_id": "../x"}`, code: 400},
		{name: "another field", body: `{"lease_id": "lse_1", "machine": "other"}`, code: 400},
	} {
		h := startHereHandler(&HereOptions{Machine: "laptop", Leases: fakeHere{tc.err}}, slog.New(slog.DiscardHandler),
			func(*http.Request) (Caller, bool) { return Caller{Customer: "shop", Agent: "local"}, true })
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, StartHerePath, strings.NewReader(tc.body)))
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.says) || strings.Contains(rec.Body.String(), "/var") {
			t.Errorf("%s = %d %s, want %d and %q", tc.name, rec.Code, rec.Body, tc.code, tc.says)
		}
	}
	rec := httptest.NewRecorder()
	startHereHandler(&HereOptions{Leases: fakeHere{}}, slog.New(slog.DiscardHandler), func(*http.Request) (Caller, bool) { return Caller{}, false }).
		ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, StartHerePath, strings.NewReader(`{"lease_id": "lse_1"}`)))
	if rec.Code != http.StatusForbidden {
		t.Errorf("no caller = %d, want 403", rec.Code)
	}
}
