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
	use     uint64
}

func (f *fakeLeases) StartOn(_ context.Context, c eventlog.CustomerID, machine, id, token string) (lease.Lease, lease.Amounts, error) {
	if c != "acme" || machine != "builder-1" || id != "l1" {
		return lease.Lease{}, lease.Amounts{}, lease.ErrNoLease
	}
	if token != "lst_l1" {
		return lease.Lease{}, lease.Amounts{}, lease.ErrStartToken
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

func (f *fakeLeases) MeasuredUse(_ context.Context, _ eventlog.CustomerID, _, _ string, peak uint64) error {
	f.use = peak
	return nil
}

func (f *fakeLeases) PodsOn(_ context.Context, c eventlog.CustomerID, machine string) ([]lease.PodHeld, error) {
	if c != "acme" || machine != "builder-1" {
		return nil, nil
	}
	return []lease.PodHeld{{LeaseID: "l1", PodUID: "3f6c1a2b-9d4e-4f5a-8b7c-0d1e2f3a4b5c", MemoryBytes: 512 << 20}}, nil
}

// A node agent reads the pods of its own node's running leases, and only
// with its certificate.
func TestPodsHandler(t *testing.T) {
	ca := newCA(t, td)
	url, client := brokerFor(t, PodsHandler(ca, nil, &fakeLeases{}))
	mine, other := certFor(t, ca, "acme", "builder-1"), certFor(t, ca, "acme", "builder-2")
	get := func(c *http.Client) (int, Pods) {
		resp, err := c.Get(url + PodsPath) //nolint:noctx // a test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var got Pods
		_ = json.NewDecoder(resp.Body).Decode(&got)
		return resp.StatusCode, got
	}
	if code, got := get(client(&mine)); code != http.StatusOK || len(got.Pods) != 1 || got.Pods[0].LeaseID != "l1" ||
		got.Pods[0].MemoryBytes != 512<<20 {
		t.Errorf("its pods: %d, %+v", code, got)
	}
	if code, got := get(client(&other)); code != http.StatusOK || got.Pods == nil || len(got.Pods) != 0 {
		t.Errorf("another node's pods: %d, %+v; want none", code, got)
	}
	if code, _ := get(client(nil)); code != http.StatusUnauthorized {
		t.Errorf("no certificate: %d, want 401", code)
	}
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
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/start", `{"start_token":"lst_other"}`); code != http.StatusForbidden || leases.started {
		t.Errorf("a start with another token: %d, want 403", code)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/start", `{"token":"lst_l1"}`); code != http.StatusBadRequest {
		t.Errorf("a start whose body is no start: %d, want 400", code)
	}
	if code, got := post(client(&mine), "/machines/v1/leases/l1/start", `{"start_token":"lst_l1"}`); code != http.StatusOK || !leases.started ||
		got.MemoryBytes != 512<<20 {
		t.Errorf("start: %d, %+v", code, got)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/start", `{"start_token":"lst_l1"}`); code != http.StatusConflict {
		t.Errorf("a second start: %d, want 409", code)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/peak", `{"memory_bytes":4096}`); code != http.StatusNoContent ||
		leases.peak != 4096 || leases.use != 0 {
		t.Errorf("peak: %d, %d", code, leases.peak)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/peak", `{"memory_bytes":2048,"without_caches":true}`); code != http.StatusNoContent ||
		leases.peak != 4096 || leases.use != 2048 {
		t.Errorf("a peak without caches: %d, %d", code, leases.use)
	}
	if code, _ := post(client(&other), "/machines/v1/leases/l1/peak", `{"memory_bytes":1}`); code != http.StatusNotFound {
		t.Errorf("another machine's peak: %d, want 404", code)
	}
	if code, _ := post(client(&mine), "/machines/v1/leases/l1/peak", `{"memory_bytes":1,"machine":"x"}`); code != http.StatusBadRequest {
		t.Errorf("a peak naming a machine: %d, want 400", code)
	}
}
