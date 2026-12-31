package learned

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// kept is how many versions of a value stay to go back to, the one in force
// among them.
const kept = 10

// Value is one version of a learned value: what it is, in the form its loop
// writes, how many runs it was learned from, and why it is so.
type Value struct {
	Version int             `json:"version"`
	Data    json.RawMessage `json:"data"`
	Runs    int             `json:"runs"`
	Why     string          `json:"why"`
	At      time.Time       `json:"at"`
}

// Learned is what one loop learned about one thing.
type Learned struct {
	Loop string   `json:"loop"`
	Of   []string `json:"of"`
	// Values are its versions, oldest first. The last is in force. It is
	// empty when an admin rolled every one back: then nothing is learned,
	// and what is fixed applies.
	Values []Value `json:"values"`
	// Last is the last version there was, in force or not.
	Last int `json:"last"`
	// RolledBackBy is the admin who last put a version back, and
	// RolledBackAt when: the loop learns only from runs after it.
	RolledBackBy string    `json:"rolled_back_by,omitempty"`
	RolledBackAt time.Time `json:"rolled_back_at,omitzero"`
}

// Now is the version in force, if one is.
func (l Learned) Now() (Value, bool) {
	if len(l.Values) == 0 {
		return Value{}, false
	}
	return l.Values[len(l.Values)-1], true
}

// View is the values learned from one customer's log. It is a views.View: it
// changes only by Apply. Make one with NewView.
type View struct{ byKey map[string]*Learned }

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View { return &View{byKey: make(map[string]*Learned)} }

func key(loop string, of []string) string {
	return loop + "\x00" + strings.Join(of, "\x00")
}

// Apply changes the view by one event. Any type of event but this package's
// leaves it as it was.
func (v *View) Apply(e eventlog.Event) error {
	if e.Type != LearnedType && e.Type != RolledBackType {
		return nil
	}
	d, by, err := readEvent(e)
	if err != nil {
		return err
	}
	k := key(e.Subject, d.Of)
	l := v.byKey[k]
	if e.Type == LearnedType {
		if l == nil {
			l = &Learned{Loop: e.Subject, Of: d.Of}
		}
		if d.Version != l.Last+1 {
			return malformedf(e, "version %d after %d", d.Version, l.Last)
		}
		l.Last = d.Version
		l.Values = append(l.Values, Value{Version: d.Version, Data: d.Value, Runs: d.Runs, Why: d.Why, At: e.Time.UTC()})
		l.Values = l.Values[max(0, len(l.Values)-kept):]
		v.byKey[k] = l
		return nil
	}
	if l == nil {
		return malformedf(e, "nothing of the kind was learned")
	}
	if now, ok := l.Now(); !ok || now.Version != d.Version {
		return malformedf(e, "version %d is not in force", d.Version)
	}
	l.Values = l.Values[:len(l.Values)-1]
	l.RolledBackBy, l.RolledBackAt = by, e.Time.UTC()
	return nil
}

// Of returns what loop learned about of, if anything.
func (v *View) Of(loop string, of ...string) (Learned, bool) {
	l, ok := v.byKey[key(loop, of)]
	if !ok {
		return Learned{}, false
	}
	return l.clone(), true
}

func (l *Learned) clone() Learned {
	c := *l
	c.Values = slices.Clone(l.Values)
	return c
}

// All returns everything learned, by loop and then by what it is about.
func (v *View) All() []Learned {
	out := make([]Learned, 0, len(v.byKey))
	for _, l := range v.byKey {
		out = append(out, l.clone())
	}
	slices.SortFunc(out, func(a, b Learned) int {
		return cmp.Or(cmp.Compare(a.Loop, b.Loop), slices.Compare(a.Of, b.Of))
	})
	return out
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) { return json.Marshal(v.All()) }

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var all []Learned
	if err := json.Unmarshal(b, &all); err != nil {
		return fmt.Errorf("learned: restore: %w", err)
	}
	byKey := make(map[string]*Learned, len(all))
	for _, l := range all {
		k := key(l.Loop, l.Of)
		if now, ok := l.Now(); byKey[k] != nil || len(l.Of) == 0 || ok && now.Version > l.Last {
			return fmt.Errorf("learned: restore: %s's value of %q is there twice, or does not hold together", l.Loop, l.Of)
		}
		byKey[k] = &l
	}
	v.byKey = byKey
	return nil
}
