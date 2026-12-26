package agentsession

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Agents come and go for as long as a broker runs: a view holds the live
// sessions and the latest stale ones, and every view of the log the same.
func TestViewForgetsSessionsLongStale(t *testing.T) {
	bot := Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}
	v, w, at := NewView(), NewView(), t0
	both := func(e eventlog.Event) {
		applyAll(t, v, []eventlog.Event{e})
		applyAll(t, w, []eventlog.Event{e})
	}
	both(registered(bot, "live", "", time.Minute, at, at.Add(time.Hour)))
	const n = 4000
	for i := range n {
		at = at.Add(2 * time.Minute) // 30 an hour
		id := "s" + strconv.Itoa(i)
		both(registered(bot, id, "", time.Minute, at, at))
		both(stale(bot.Customer, id, at, at))
		if i == n/2 {
			b, err := w.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if w = NewView(); w.Restore(b) != nil {
				t.Fatal("restore")
			}
		}
	}
	if got := len(v.Sessions()); got > keptLatest+keptSlack+1 || got+v.Forgotten() != n+1 {
		t.Errorf("the view holds %d sessions and forgot %d of %d", got, v.Forgotten(), n+1)
	}
	if _, ok := v.Session("live"); !ok {
		t.Error("a live session was forgotten")
	}
	if !reflect.DeepEqual(v.Sessions(), w.Sessions()) || v.Forgotten() != w.Forgotten() {
		t.Error("a view restored from a snapshot holds other sessions")
	}

	// An older broker may still hear from a forgotten session.
	both(heartbeat(bot, "s0", "", at, at))
	if _, ok := v.Session("s0"); ok {
		t.Error("a heartbeat brought a forgotten session back")
	}
}

// Many sessions that went stale in the last hour are all kept.
func TestViewKeepsTheLastHoursSessions(t *testing.T) {
	bot := Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}
	v := NewView()
	const n = keptLatest + 3*keptSlack
	for i := range n {
		at, id := t0.Add(time.Duration(i)*time.Second), "s"+strconv.Itoa(i)
		applyAll(t, v, []eventlog.Event{registered(bot, id, "", time.Minute, at, at), stale(bot.Customer, id, at, at)})
	}
	if got := len(v.Sessions()); got != n {
		t.Errorf("the view holds %d of %d sessions of the last hour", got, n)
	}
}
