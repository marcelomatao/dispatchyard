package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// listenerName is the application_name of the listening connection, so an
// operator can tell it apart in pg_stat_activity.
const listenerName = "dispatchyard listener"

// Reconnect delays after the listening connection is lost.
const (
	minRetry = 100 * time.Millisecond
	maxRetry = 5 * time.Second
)

// listener holds one connection per store that LISTENs on the store's channel
// and wakes the waiters of the customer each notification names. Appends send
// notifyKey(customer) as the payload, so the channel never carries customer
// ids to whoever else listens on it.
type listener struct {
	cfg     *pgx.ConnConfig
	channel string

	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{} // by notifyKey
}

func newListener(cfg *pgx.ConnConfig, channel string) *listener {
	cfg = cfg.Copy()
	cfg.RuntimeParams["application_name"] = listenerName
	return &listener{cfg: cfg, channel: channel, waiters: make(map[string]map[chan struct{}]struct{})}
}

// notifyKey is the notification payload for a customer's appends.
func notifyKey(c eventlog.CustomerID) string {
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:16])
}

// subscribe returns a channel that receives a value whenever the customer may
// have new events, and a function that ends the subscription. A waiter
// subscribes first and checks the head after, so no event slips between the
// two. The channel has room for one value: one pending wake is enough, since
// the waiter re-reads the head after it.
func (l *listener) subscribe(c eventlog.CustomerID) (<-chan struct{}, func()) {
	key, ch := notifyKey(c), make(chan struct{}, 1)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiters[key] == nil {
		l.waiters[key] = make(map[chan struct{}]struct{})
	}
	l.waiters[key][ch] = struct{}{}
	return ch, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.waiters[key], ch)
		if len(l.waiters[key]) == 0 {
			delete(l.waiters, key)
		}
	}
}

// run listens until ctx ends, connecting again whenever the connection is
// lost. Notifications sent while it is not listening are lost, so each time
// LISTEN takes effect it wakes every waiter to re-read its head.
func (l *listener) run(ctx context.Context) {
	delay := minRetry
	for {
		if l.listen(ctx) {
			delay = minRetry
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(2*delay, maxRetry)
	}
}

// listen runs one connection until it fails or ctx ends, and reports whether
// it got as far as listening.
func (l *listener) listen(ctx context.Context) (listened bool) {
	conn, err := pgx.ConnectConfig(ctx, l.cfg)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }() // the connection is done with either way
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{l.channel}.Sanitize()); err != nil {
		return false
	}
	l.wake("")
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return true
		}
		l.wake(n.Payload)
	}
}

// wake wakes the waiters for key, or every waiter when key is empty.
func (l *listener) wake(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if key != "" {
		wakeAll(l.waiters[key])
		return
	}
	for _, chans := range l.waiters {
		wakeAll(chans)
	}
}

func wakeAll(chans map[chan struct{}]struct{}) {
	for ch := range chans {
		select {
		case ch <- struct{}{}:
		default: // a wake is already pending
		}
	}
}
