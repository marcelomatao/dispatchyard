package server

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A removal that the log records and whose key is still there, as when the
// one who removed it was cut off, is finished by the running broker.
func TestTheBrokerFinishesRemovals(t *testing.T) {
	const acme = eventlog.CustomerID("acme")
	master, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	store, keys := memory.New(), sealing.NewKeyring(master, sealing.NewMemoryKeyStore())
	s, err := agentsession.New(store, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(), blocker.Caller{Customer: acme, Agent: "bot"},
		blocker.Input{SessionID: s.ID, Question: "Call Maria?", HoldsUp: "x", Level: "A"})
	if err != nil {
		t.Fatal(err)
	}
	// The one who removes it has other keys, so the broker's stay.
	elsewhere := sealing.NewKeyring(master, sealing.NewMemoryKeyStore())
	if err := elsewhere.EnsureKey(t.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if err := erase.NewService(store, elsewhere, nil).Record(t.Context(), "root", acme, b.ID); err != nil {
		t.Fatal(err)
	}
	if open, err := keys.StillOpen(t.Context(), acme, []string{b.ID}); err != nil || len(open) != 1 {
		t.Fatalf("before: %v are open, %v", open, err)
	}
	ticks := make(chan time.Time)
	stop := AgentSessions{Store: store, Keys: keys, Ticks: ticks}.startSweeper(t.Context(), []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- time.Now()
	ticks <- time.Now() // the first sweep is over
	if _, err := keys.Encrypt(t.Context(), acme, b.ID, []byte("x"), nil); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("after: %v", err)
	}
}
