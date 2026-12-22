package resource

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func appendAll(t *testing.T, s eventlog.Store, events []eventlog.Event) {
	t.Helper()
	head, err := s.Head(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	sealed := make([]eventlog.Event, len(events))
	at := head
	for i, e := range events {
		sealed[i] = e.Seal(at)
		at = sealed[i].Anchor()
	}
	if err := s.Append(t.Context(), head, sealed); err != nil {
		t.Fatal(err)
	}
}

// Read catches the view up with the log each time, so a report appended
// after the first read shows on the next one.
func TestServiceReadsTheLog(t *testing.T) {
	store := memory.New()
	svc := NewService(store, nil)
	events := seeded(t)
	appendAll(t, store, events[:3])
	var n int
	if err := svc.Read(t.Context(), acme, func(v *View) { n = len(v.Machines()) }); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("machines after the first reports: %d, want 2", n)
	}
	appendAll(t, store, events[3:])
	var free uint64
	if err := svc.Read(t.Context(), acme, func(v *View) {
		m, _ := v.Machine("builder-1")
		free = m.Memory.Free
	}); err != nil {
		t.Fatal(err)
	}
	if free != 10*gib {
		t.Errorf("builder-1 has %d bytes free, want the latest report's %d", free, 10*gib)
	}
	var none int
	if err := svc.Read(t.Context(), "globex", func(v *View) { none = len(v.Machines()) }); err != nil || none != 0 {
		t.Errorf("another customer's machines: %d, %v; want none", none, err)
	}
}

// flaky is a store whose next read fails once.
type flaky struct {
	eventlog.Store
	fail bool
}

func (f *flaky) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if f.fail {
		f.fail = false
		return nil, errors.New("the store is down")
	}
	return f.Store.Read(ctx, c, from, limit)
}

// A read that fails leaves no stopped view behind: the next read starts
// over from the log.
func TestServiceStartsOverAfterAFailedRead(t *testing.T) {
	store := &flaky{Store: memory.New(), fail: true}
	svc := NewService(store, nil)
	appendAll(t, store, seeded(t)[:1])
	if err := svc.Read(t.Context(), acme, func(*View) {}); err == nil {
		t.Fatal("read with the store down = nil error")
	}
	var n int
	if err := svc.Read(t.Context(), acme, func(v *View) { n = len(v.Machines()) }); err != nil || n != 1 {
		t.Errorf("read after a failed one: %d machines, %v; want 1, nil", n, err)
	}
}

// A report is checked, recorded in the customer's log by its actor, and
// read back; one that cannot be true records nothing.
func TestServiceReports(t *testing.T) {
	store := memory.New()
	clock := func() time.Time { return t0 }
	svc := NewService(store, clock)
	if err := svc.ReportMachine(t.Context(), acme, "node:builder-1", builder()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReportAccount(t.Context(), acme, "broker", account()); err != nil {
		t.Fatal(err)
	}
	bad := builder()
	bad.Disk.Free = bad.Disk.Total + 1
	if err := svc.ReportMachine(t.Context(), acme, "node:builder-1", bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("an impossible report: %v, want ErrInvalid", err)
	}
	if head, err := store.Head(t.Context(), acme); err != nil || head.Seq != 2 {
		t.Errorf("the log holds %d events, %v; want the 2 good reports", head.Seq, err)
	}
	var m MachineRoom
	var accounts int
	if err := svc.Read(t.Context(), acme, func(v *View) { m, _ = v.Machine("builder-1"); accounts = len(v.Accounts()) }); err != nil {
		t.Fatal(err)
	}
	if m.ReportedBy != "node:builder-1" || !m.ReportedAt.Equal(t0) || accounts != 1 {
		t.Errorf("read back %+v and %d accounts", m, accounts)
	}
}
