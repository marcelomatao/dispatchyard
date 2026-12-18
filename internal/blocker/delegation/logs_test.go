package delegation

import (
	"context"
	"errors"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func TestLogsAppendAndRead(t *testing.T) {
	store := memory.New()
	l := newLogs(store)
	e := mustGranted(t, staging())
	if err := l.append(t.Context(), "acme", func(*View) ([]eventlog.Event, error) {
		return []eventlog.Event{e}, nil
	}); err != nil {
		t.Fatal(err)
	}
	var got []Delegation
	if err := l.read(t.Context(), "acme", func(v *View) { got = v.Delegations() }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "dlg_1" {
		t.Errorf("read %+v", got)
	}
	// Another customer's view is its own.
	if err := l.read(t.Context(), "globex", func(v *View) { got = v.Delegations() }); err != nil || len(got) != 0 {
		t.Errorf("globex read %+v, %v", got, err)
	}
}

// A decision's own error comes back as it is and keeps the view; any other
// error drops it, and the next call starts again from the log.
func TestLogsKeepTheViewOnARefusal(t *testing.T) {
	l := newLogs(memory.New())
	mine := errors.New("refused")
	err := l.append(t.Context(), "acme", func(*View) ([]eventlog.Event, error) { return nil, mine })
	if err != mine { //nolint:errorlint // the very error, unwrapped
		t.Errorf("append: %v, want the decision's own error", err)
	}
	first := l.byCustomer["acme"].r
	if first == nil {
		t.Fatal("a refusal dropped the view")
	}
	broken := &failingStore{Store: memory.New()}
	l = newLogs(broken)
	if err := l.read(t.Context(), "acme", func(*View) {}); err != nil {
		t.Fatal(err)
	}
	broken.fail = true
	if err := l.read(t.Context(), "acme", func(*View) {}); err == nil {
		t.Fatal("a read from a failing store succeeded")
	}
	if l.byCustomer["acme"].r != nil {
		t.Error("a failed read kept its view")
	}
	broken.fail = false
	if err := l.read(t.Context(), "acme", func(*View) {}); err != nil {
		t.Errorf("the next read: %v", err)
	}
}

// failingStore fails every Head and Read while fail is set.
type failingStore struct {
	eventlog.Store
	fail bool
}

var errStore = errors.New("store down")

func (s *failingStore) Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	if s.fail {
		return eventlog.Anchor{}, errStore
	}
	return s.Store.Head(ctx, c)
}

func (s *failingStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if s.fail {
		return nil, errStore
	}
	return s.Store.Read(ctx, c, from, limit)
}
