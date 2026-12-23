package dispatchyard

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// The lease events a waiting WithLease acts on.
const (
	typeLeaseGranted  = "dev.dispatchyard.lease.granted"
	typeLeaseReleased = "dev.dispatchyard.lease.released"
)

// grantWatch hears a customer's lease events while WithLease waits for a
// queued lease's grant.
type grantWatch struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when Subscribe returns

	mu     sync.Mutex
	events []Event
	more   chan struct{} // signalled when events grow
	once   sync.Once
}

// markEvery is how often watchGrants sends a heartbeat until its
// subscription delivers an event.
const markEvery = 500 * time.Millisecond

// watchGrants subscribes to lease events for up to wait, before the lease
// is asked for, so that its grant cannot come before the subscription
// starts. To know that it has started, it sends heartbeats for session,
// each of which the broker records as an event, until the subscription
// delivers its first event: every event after that one, the lease's
// included, reaches it. If none comes, or a heartbeat is refused, the
// watch has stopped by the time it returns, and a queued lease is given
// up at once, as with no wait.
func (c *Client) watchGrants(ctx context.Context, session string, wait time.Duration) *grantWatch {
	wctx, cancel := context.WithTimeout(ctx, wait)
	w := &grantWatch{ctx: wctx, cancel: cancel, done: make(chan struct{}), more: make(chan struct{}, 1)}
	go func() {
		defer close(w.done)
		// However the subscription ends, the watch ends with it, and a
		// queued lease is given up: its error changes nothing.
		_ = c.Subscribe(wctx, SubscribeInput{Kinds: []EventKind{KindAgent, KindLease}}, w.add)
	}()
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-w.more:
			w.signal() // left set for until
			return w
		case <-w.done:
			w.stop()
			return w
		case <-wctx.Done():
			w.stop()
			return w
		case <-t.C:
			if _, err := c.Heartbeat(wctx, HeartbeatInput{SessionID: session}); err != nil {
				w.stop()
				return w
			}
			t.Reset(markEvery)
		}
	}
}

func (w *grantWatch) add(e Event) error {
	w.mu.Lock()
	w.events = append(w.events, e)
	w.mu.Unlock()
	w.signal()
	return nil
}

func (w *grantWatch) signal() {
	select {
	case w.more <- struct{}{}:
	default:
	}
}

// until waits for l's grant, or its release by the broker, and returns l
// as it then is; when the watch ends first, it returns l as it was.
func (w *grantWatch) until(l Lease) Lease {
	seen := 0
	for {
		w.mu.Lock()
		events := w.events[seen:]
		seen = len(w.events)
		w.mu.Unlock()
		for _, e := range events {
			if e.Kind != KindLease || e.Subject != l.ID {
				continue
			}
			switch e.Type {
			case typeLeaseGranted:
				l.State, l.Reason = "granted", ""
				return l
			case typeLeaseReleased:
				var d struct {
					Reason string `json:"reason"`
				}
				_ = json.Unmarshal(e.Data, &d)
				l.State, l.Reason = "released", d.Reason
				return l
			}
		}
		select {
		case <-w.more:
		case <-w.ctx.Done():
			return l
		}
	}
}

// stop ends the subscription and waits for it. It may be called again.
func (w *grantWatch) stop() {
	w.once.Do(func() {
		w.cancel()
		<-w.done
	})
}
