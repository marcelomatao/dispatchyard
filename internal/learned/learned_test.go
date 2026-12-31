package learned_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var (
	t0    = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	admin = role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	of    = []string{"test", "acme/shop", "make check"}
)

func value(after int, n int) learned.New {
	return learned.New{Of: of, Data: map[string]int{"n": n}, Runs: n, After: after, Why: "p95 of its runs"}
}

func read(t *testing.T, s *learned.Service, c eventlog.CustomerID) learned.Learned {
	t.Helper()
	var l learned.Learned
	if err := s.Read(t.Context(), c, func(v *learned.View) { l, _ = v.Of("sizes", of...) }); err != nil {
		t.Fatal(err)
	}
	return l
}

func now(l learned.Learned) string {
	v, ok := l.Now()
	if !ok {
		return "none"
	}
	return string(v.Data)
}

// Any value can go back a version, one after another, to none at all, and a
// new one goes on from there. Another customer sees nothing of it.
func TestAnyValueGoesBack(t *testing.T) {
	at := t0
	s := learned.NewService(memory.New(), func() time.Time { return at })
	for i := range 3 {
		if n, err := s.Put(t.Context(), "acme", "sizes", []learned.New{value(i, i+1)}); err != nil || n != 1 {
			t.Fatalf("Put %d = %d, %v", i, n, err)
		}
	}
	for n, want := range map[int]string{3: `{"n":2}`} {
		if err := s.RollBack(t.Context(), admin, "acme", "sizes", of, n); err != nil {
			t.Fatal(err)
		}
		if l := read(t, s, "acme"); now(l) != want || l.Last != 3 || l.RolledBackBy != "root@example.test" || !l.RolledBackAt.Equal(at) {
			t.Errorf("after rolling back %d: %+v", n, l)
		}
	}
	if err := s.RollBack(t.Context(), admin, "acme", "sizes", of, 3); !errors.Is(err, learned.ErrNotNow) {
		t.Errorf("a version out of force rolled back: %v", err)
	}
	for _, n := range []int{2, 1} {
		if err := s.RollBack(t.Context(), admin, "acme", "sizes", of, n); err != nil {
			t.Fatal(err)
		}
	}
	if l := read(t, s, "acme"); now(l) != "none" || l.Last != 3 {
		t.Errorf("with every version rolled back: %+v", l)
	}
	if err := s.RollBack(t.Context(), admin, "acme", "sizes", of, 1); !errors.Is(err, learned.ErrNotNow) {
		t.Errorf("nothing rolled back: %v", err)
	}
	stale := value(3, 9) // learned before the rollbacks
	if n, err := s.Put(t.Context(), "acme", "sizes", []learned.New{stale}); err != nil || n != 0 {
		t.Errorf("a value learned before a rollback was put: %d, %v", n, err)
	}
	stale.RolledBackAt = at
	if n, err := s.Put(t.Context(), "acme", "sizes", []learned.New{stale}); err != nil || n != 1 || now(read(t, s, "acme")) != `{"n":9}` {
		t.Errorf("a value learned after it: %d, %v", n, err)
	}
	if l := read(t, s, "other"); l.Last != 0 {
		t.Errorf("another customer sees %+v", l)
	}
}

func TestOnlyAnAdminRollsBack(t *testing.T) {
	s := learned.NewService(memory.New(), nil)
	if _, err := s.Put(t.Context(), "acme", "sizes", []learned.New{value(0, 1)}); err != nil {
		t.Fatal(err)
	}
	for name, by := range map[string]role.Identity{
		"nobody": {}, "an operator": role.NewIdentity("bob@example.test", role.LevelD, role.Operator),
		"a viewer": role.NewIdentity("eve@example.test", 0, role.Viewer), "an admin with no name": role.NewIdentity("", 0, role.Admin),
	} {
		if err := s.RollBack(t.Context(), by, "acme", "sizes", of, 1); !errors.Is(err, learned.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", name, err)
		}
	}
}

func TestPutRefuses(t *testing.T) {
	s := learned.NewService(memory.New(), nil)
	for name, vs := range map[string][]learned.New{
		"no runs": {{Of: of, Data: 1}}, "nothing it is about": {{Data: 1, Runs: 1}}, "two for one": {value(0, 1), value(0, 2)},
		"no JSON": {{Of: of, Data: func() {}, Runs: 1}}, "a separator": {{Of: []string{"a\x00b"}, Data: 1, Runs: 1}},
	} {
		if n, err := s.Put(t.Context(), "acme", "sizes", vs); !errors.Is(err, learned.ErrInvalid) || n != 0 {
			t.Errorf("%s: %d, %v", name, n, err)
		}
	}
	long := value(0, 1)
	long.Why = "x" + strings.Repeat("é", learned.MaxWhy)
	if _, err := s.Put(t.Context(), "acme", "sizes", []learned.New{long}); err != nil {
		t.Fatal(err)
	}
	if v, _ := read(t, s, "acme").Now(); len(v.Why) != learned.MaxWhy-1 || !strings.HasSuffix(v.Why, "é") {
		t.Errorf("a long reason is kept as %d bytes", len(v.Why))
	}
}

// The view reads back what it snapshots, keeps only the last ten versions,
// and refuses events that do not follow from the ones before.
func TestView(t *testing.T) {
	v := learned.NewView()
	apply := func(typ, actor string, data map[string]any) error {
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return v.Apply(eventlog.Event{Type: typ, Subject: "sizes", Actor: actor, Time: t0, Data: b, SchemaVersion: 1})
	}
	for i := 1; i <= 12; i++ {
		if err := apply(learned.LearnedType, "broker", map[string]any{"of": of, "version": i, "value": i, "runs": i}); err != nil {
			t.Fatal(err)
		}
	}
	if l := v.All(); len(l) != 1 || len(l[0].Values) != 10 || now(l[0]) != "12" {
		t.Errorf("all: %+v", l)
	}
	for name, tc := range map[string]struct {
		typ, actor string
		data       map[string]any
	}{
		"a version left out":        {learned.LearnedType, "broker", map[string]any{"of": of, "version": 14, "value": 1, "runs": 1}},
		"a person's value":          {learned.LearnedType, "person:bob", map[string]any{"of": of, "version": 13, "value": 1, "runs": 1}},
		"no runs":                   {learned.LearnedType, "broker", map[string]any{"of": of, "version": 13, "value": 1}},
		"no value":                  {learned.LearnedType, "broker", map[string]any{"of": of, "version": 13, "runs": 1}},
		"about nothing":             {learned.LearnedType, "broker", map[string]any{"version": 1, "value": 1, "runs": 1}},
		"the broker's rollback":     {learned.RolledBackType, "broker", map[string]any{"of": of, "version": 12}},
		"another version's":         {learned.RolledBackType, "person:bob", map[string]any{"of": of, "version": 11}},
		"of what was never learned": {learned.RolledBackType, "person:bob", map[string]any{"of": []string{"x"}, "version": 1}},
	} {
		if err := apply(tc.typ, tc.actor, tc.data); !errors.Is(err, learned.ErrMalformed) {
			t.Errorf("%s: %v, want ErrMalformed", name, err)
		}
	}
	if err := v.Apply(eventlog.Event{Type: learned.LearnedType, SchemaVersion: 2}); !errors.Is(err, learned.ErrMalformed) {
		t.Errorf("another schema: %v", err)
	}
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	again := learned.NewView()
	if err := again.Restore(b); err != nil || !reflect.DeepEqual(again.All(), v.All()) {
		t.Errorf("restored: %+v, %v", again.All(), err)
	}
	for _, bad := range []string{"{", `[{"loop":"a"}]`, `[{"loop":"a","of":["b"]},{"loop":"a","of":["b"]}]`, `[{"loop":"a","of":["b"],"values":[{"version":2}],"last":1}]`} {
		if err := again.Restore([]byte(bad)); err == nil {
			t.Errorf("restored %s", bad)
		}
	}
}
