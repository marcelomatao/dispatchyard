package delegation

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func mustGranted(t *testing.T, d Delegation) eventlog.Event {
	t.Helper()
	e, err := grantedEvent(d)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustRevoked(t *testing.T, c eventlog.CustomerID, id, by string, at time.Time) eventlog.Event {
	t.Helper()
	e, err := revokedEvent(c, id, by, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEventsCarryTheDelegation(t *testing.T) {
	e := mustGranted(t, staging())
	if e.Type != GrantedType || e.Subject != "dlg_1" || e.Customer != "acme" ||
		e.Actor != "person:root@example.com" || !e.Time.Equal(staging().GrantedAt) || e.SchemaVersion != 1 {
		t.Errorf("granted event = %+v", e)
	}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"delegation_id": "dlg_1", "agent": "release-manager", "max_level": "C",
		"agents": []any{"deployer", "tester"}, "expires_at": "2026-12-19T09:00:00Z",
	}
	if !reflect.DeepEqual(data, want) {
		t.Errorf("granted data = %v, want %v", data, want)
	}
	r := mustRevoked(t, "acme", "dlg_1", "root@example.com", now)
	if r.Type != RevokedType || r.Subject != "dlg_1" || r.Customer != "acme" ||
		r.Actor != "person:root@example.com" || !r.Time.Equal(now) || string(r.Data) != `{"delegation_id":"dlg_1"}` {
		t.Errorf("revoked event = %+v, data %s", r, r.Data)
	}
}

func TestGrantedEventRefusesWhatTheLogCannotHold(t *testing.T) {
	d := staging()
	d.By = ""
	if _, err := grantedEvent(d); err == nil {
		t.Error("a delegation by no one made an event")
	}
	d = staging()
	d.MaxLevel = blocker.Level(9)
	if _, err := grantedEvent(d); err == nil {
		t.Error("a delegation with no valid level made an event")
	}
}

func TestEventsReadBack(t *testing.T) {
	d := staging()
	got, err := readGranted(mustGranted(t, d))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, d) {
		t.Errorf("readGranted =\n%+v\nwant\n%+v", got, d)
	}
	id, by, err := readRevoked(mustRevoked(t, "acme", "dlg_1", "root@example.com", now))
	if err != nil || id != "dlg_1" || by != "root@example.com" {
		t.Errorf("readRevoked = %q, %q, %v", id, by, err)
	}
	bad := mustGranted(t, d)
	bad.Actor = "agent:mgr"
	if _, err := readGranted(bad); !errors.Is(err, ErrMalformed) {
		t.Errorf("readGranted of an agent's event: %v, want ErrMalformed", err)
	}
}
