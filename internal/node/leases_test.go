package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// fakeLeases holds lease l1 on builder-1 of acme.
type fakeLeases struct {
	started bool
	peak    uint64
}

func (f *fakeLeases) StartOn(_ context.Context, c eventlog.CustomerID, machine, id string) (lease.Lease, lease.Amounts, error) {
	if c != "acme" || machine != "builder-1" || id != "l1" {
		return lease.Lease{}, lease.Amounts{}, lease.ErrNoLease
	}
	if f.started {
		return lease.Lease{}, lease.Amounts{}, fmt.Errorf("%w: running", lease.ErrMove)
	}
	f.started = true
	return lease.Lease{ID: id}, lease.Amounts{MemoryBytes: 512 << 20}, nil
}

func (f *fakeLeases) Measured(_ context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error {
	if c != "acme" || machine != "builder-1" || id != "l1" {
		return lease.ErrNoLease
	}
	f.peak = peak
	return nil
}

// A machine starts the leases granted on it, once, gets their cap, and
// records their peak; another machine finds none of them.
func TestLeasesHandler(t *testing.T) {
	ca := newCA(t, td)
	leases := &fakeLeases{}
	url, client := brokerFor(t, LeasesHandler(ca, nil, leases))
	mine, other := certFor(t, ca, "acme", "builder-1"), certFor(t, ca, "acme", "builder-2")
	post := func(c *http.Client, path, body string) (int, Cap) {
		resp, err := c.Post(url+path, "application/json", strings.NewReader(body)) //nolint:noctx // a test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var got Cap
		_ = json.NewDecoder(resp.Body).Decode(&got)
		return resp.StatusCode, got
	}
	if code, _ := post(client(&other), "/machines/v1/leases/l1/start", ""); code != http.StatusNotFound {
		t.Errorf("another machine's start: %d, want 404", code)
	}
	if code, _ := post(client(nil), "/machines/v1/leases/l1/start", ""); code != http.StatusUnauthorized {
		t.Errorf("no certificate: %d, want 401", code)
	}
	if code, got := post(client(&mine), "/machines/v1/leases/l1/start", ""); code != http.StatusOK || !leases.started ||
		got.MemoryBytes != 512<<20 {
		t.Errorf("start: %d, %+v", code, got)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/start", ""); code != http.StatusConflict {
		t.Errorf("a second start: %d, want 409", code)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/peak", `{"memory_bytes":4096}`); code != http.StatusNoContent ||
		leases.peak != 4096 {
		t.Errorf("peak: %d, %d", code, leases.peak)
	}
	if code, _ := post(client(&other), "/machines/v1/leases/l1/peak", `{"memory_bytes":1}`); code != http.StatusNotFound {
		t.Errorf("another machine's peak: %d, want 404", code)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/peak", `{"memory_bytes":1,"machine":"x"}`); code != http.StatusBadRequest {
		t.Errorf("a peak naming a machine: %d, want 400", code)
	}
}
