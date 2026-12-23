package join

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeTimer moves the clock forward by what is waited for, at once.
type fakeTimer struct {
	mu    sync.Mutex
	clk   *clock
	waits []time.Duration
}

func (f *fakeTimer) after(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, d)
	f.clk.now = f.clk.now.Add(d)
	ch := make(chan time.Time, 1)
	ch <- f.clk.now
	return ch
}

func (f *fakeTimer) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clk.now
}

// The node agent renews its certificate when two thirds of its life have
// passed, again and again, saving each; if the broker refuses until the
// certificate expires, the machine must join again.
func TestKeepRenewed(t *testing.T) {
	s, clk := newService(t)
	c := broker(t, s)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Join(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	if err := SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTimer{clk: clk}
	ctx, cancel := context.WithCancel(t.Context())
	var renewed []*Identity
	err = KeepRenewed(ctx, c, dir, RenewOptions{Clock: ft.now, After: ft.after, Renewed: func(id *Identity) {
		renewed = append(renewed, id)
		if len(renewed) == 3 {
			cancel()
		}
	}})
	if err != nil || len(renewed) != 3 {
		t.Fatalf("KeepRenewed = %v after %d renewals", err, len(renewed))
	}
	saved, err := LoadIdentity(dir)
	if err != nil || !saved.Cert.Equal(renewed[2].Cert) {
		t.Errorf("the saved identity is not the last renewed: %v", err)
	}
	// Each renewal came two thirds into the certificate's life, an hour
	// and the minute before it starts for a clock that is behind.
	for _, w := range ft.waits[:3] {
		if w != 61*time.Minute*2/3-time.Minute {
			t.Errorf("waited %v", ft.waits)
		}
	}

	// The broker forgets the machine: every renewal is refused.
	other, _ := newService(t)
	ft.waits = nil
	err = KeepRenewed(t.Context(), broker(t, other), dir, RenewOptions{Clock: ft.now, After: ft.after})
	if !errors.Is(err, ErrExpired) {
		t.Errorf("refused until it expired: %v, want ErrExpired", err)
	}
	if len(ft.waits) < 20 {
		t.Errorf("tried again only %d times", len(ft.waits))
	}
}
