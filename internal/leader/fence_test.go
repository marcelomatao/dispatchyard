package leader

import (
	"context"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// fencing is a store that records the fence of each append.
type fencing struct {
	*memory.Store
	fences []Fence
}

func (s *fencing) AppendFenced(ctx context.Context, after eventlog.Anchor, events []eventlog.Event, f Fence) error {
	s.fences = append(s.fences, f)
	return s.Append(ctx, after, events)
}

// A fenced store makes every append under its fence; one that cannot check
// a fence, a single broker's, is used as it is.
func TestFenced(t *testing.T) {
	f := Fence{Name: "scheduler", Term: 7}
	plain := memory.New()
	if Fenced(plain, f) != eventlog.Store(plain) {
		t.Error("a store that cannot check fences was wrapped")
	}
	s := &fencing{Store: memory.New()}
	store := Fenced(s, f)
	if err := store.Append(t.Context(), eventlog.Anchor{}, storetest.Events("acme", eventlog.Anchor{}, 1)); err != nil {
		t.Fatal(err)
	}
	if len(s.fences) != 1 || s.fences[0] != f {
		t.Errorf("appends made under %v, want one under %v", s.fences, f)
	}
	if head, err := store.Head(t.Context(), "acme"); err != nil || head.Seq != 1 {
		t.Errorf("head through the fenced store: %v, %v", head, err)
	}
}
