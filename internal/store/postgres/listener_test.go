//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

// TestIntegrationListenerWakesWaiters checks that a notification wakes only
// its customer's waiters, and that after the listening connection is killed
// the listener connects again, wakes everyone (a notification may have been
// lost meanwhile) and goes on delivering.
func TestIntegrationListenerWakesWaiters(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	l := newListener(f.config(t, f.app).ConnConfig, f.schema)
	acme, stopAcme := l.subscribe("acme")
	defer stopAcme()
	globex, stopGlobex := l.subscribe("globex")
	defer stopGlobex()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { l.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	wantWake(t, acme, "acme, once listening")
	wantWake(t, globex, "globex, once listening")

	notify := func() {
		f.exec(t, f.super, "SELECT pg_notify($1, $2)", f.schema, notifyKey("acme"))
	}
	notify()
	wantWake(t, acme, "acme, on its notification")
	select {
	case <-globex:
		t.Fatal("globex woke on acme's notification")
	default:
	}

	var killed int
	if err := f.super.QueryRow(t.Context(), `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE usename = $1 AND application_name = $2`, f.app, listenerName).Scan(&killed); err != nil || killed != 1 {
		t.Fatalf("kill the listening connection: killed %d, %v; want 1", killed, err)
	}
	wantWake(t, acme, "acme, listening again")
	wantWake(t, globex, "globex, listening again")
	notify()
	wantWake(t, acme, "acme, on a notification after reconnecting")
}

func wantWake(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("no wake within 10s: %s", what)
	}
}
