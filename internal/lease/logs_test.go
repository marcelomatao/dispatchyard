package lease

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// slowStore ends the context of its second read with end, and notes where
// each read began.
type slowStore struct {
	eventlog.Store
	end  context.CancelFunc
	from []uint64
}

func (s *slowStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if s.from = append(s.from, from); len(s.from) == 2 {
		s.end()
		return nil, ctx.Err()
	}
	return s.Store.Read(ctx, c, from, limit)
}

// A read of the leases that its context cuts short keeps what it read, and
// the next one goes on from there.
func TestACutReadKeepsWhatItRead(t *testing.T) {
	store := memory.New()
	machines := resource.NewService(store, func() time.Time { return t0 })
	for range views.DefaultPageSize + 1 {
		if err := machines.ReportMachine(t.Context(), acme, "node:m", resource.Machine{Name: "m", Memory: resource.Amount{Total: gib}}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, end := context.WithCancel(t.Context())
	defer end()
	slow := &slowStore{Store: store, end: end}
	svc := NewService(slow, Options{})
	if err := svc.Read(ctx, acme, func(*View) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read cut short: %v, want context.Canceled", err)
	}
	if err := svc.Read(t.Context(), acme, func(*View) {}); err != nil {
		t.Fatal(err)
	}
	if want := []uint64{1, views.DefaultPageSize + 1, views.DefaultPageSize + 1}; !slices.Equal(slow.from, want) {
		t.Errorf("the reads began at %v, want %v", slow.from, want)
	}
}
