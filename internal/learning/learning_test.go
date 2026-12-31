package learning

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

type loop struct {
	name  string
	learn func(context.Context, eventlog.CustomerID) (int, error)
}

func (l loop) Name() string { return l.name }
func (l loop) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	return l.learn(ctx, c)
}

// A loop that hangs, fails or panics stops no other, and each is tried again.
func TestLoopsRunByThemselves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var log bytes.Buffer
		ran := map[string]int{}
		count := func(name string) {
			mu.Lock()
			defer mu.Unlock()
			ran[name]++
		}
		release := make(chan struct{})
		stop := Start(t.Context(), []Loop{
			loop{"hangs", func(context.Context, eventlog.CustomerID) (int, error) { count("hangs"); <-release; return 0, nil }},
			loop{"slow", func(ctx context.Context, _ eventlog.CustomerID) (int, error) {
				count("slow")
				<-ctx.Done()
				return 0, ctx.Err()
			}},
			loop{"fails", func(context.Context, eventlog.CustomerID) (int, error) {
				count("fails")
				return 0, errors.New("no luck")
			}},
			loop{"panics", func(context.Context, eventlog.CustomerID) (int, error) { count("panics"); panic("a bug") }},
			loop{"works", func(_ context.Context, c eventlog.CustomerID) (int, error) {
				count("works " + string(c))
				return 2, nil
			}},
		}, Options{Customers: []eventlog.CustomerID{"acme", "beta"}, Every: time.Second, BatchTime: 3 * time.Second,
			Logger: slog.New(slog.NewTextHandler(&log, nil))})
		time.Sleep(9*time.Second + time.Millisecond)
		mu.Lock()
		for name, least := range map[string]int{"hangs": 1, "slow": 3, "fails": 20, "panics": 20, "works acme": 10, "works beta": 10} {
			if ran[name] != least {
				t.Errorf("%s ran %d times, want %d", name, ran[name], least)
			}
		}
		mu.Unlock()
		began := time.Now()
		stop(5 * time.Second)
		if waited := time.Since(began); waited != 5*time.Second {
			t.Errorf("stop waited %s for a loop that hangs, want 5s", waited)
		}
		close(release)
		synctest.Wait()
		for _, says := range []string{"the loop panicked: a bug", "no luck", "deadline exceeded", "loop=works customer=beta values=2"} {
			if !strings.Contains(log.String(), says) {
				t.Errorf("the log lacks %q", says)
			}
		}
	})
}

func TestStopWaitsForABatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var order []string
		stop := Start(t.Context(), []Loop{loop{"a", func(ctx context.Context, _ eventlog.CustomerID) (int, error) {
			<-ctx.Done()
			time.Sleep(time.Second)
			order = append(order, "batch")
			return 0, nil
		}}}, Options{Customers: []eventlog.CustomerID{"acme"}})
		synctest.Wait()
		stop(time.Minute)
		order = append(order, "stopped")
		if !slices.Equal(order, []string{"batch", "stopped"}) {
			t.Errorf("order %v", order)
		}
	})
}
