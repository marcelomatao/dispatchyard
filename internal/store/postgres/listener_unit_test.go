package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestListenerSubscriptionEnds(t *testing.T) {
	cfg, err := pgx.ParseConfig("postgres://dispatchyard@example.invalid/unused")
	if err != nil {
		t.Fatal(err)
	}
	l := newListener(cfg, "unused")
	ch, stop := l.subscribe("acme")
	stop()
	l.wake(notifyKey("acme"))
	l.wake("")
	select {
	case <-ch:
		t.Fatal("an ended subscription was woken")
	default:
	}
	if len(l.waiters) != 0 {
		t.Fatalf("%d keys left after the only subscription ended", len(l.waiters))
	}
}
