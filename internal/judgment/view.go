package judgment

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// callsKept is how far back a View counts model calls.
const callsKept = time.Hour

// View is what one customer's log says of judgment: the notes, the open
// blockers that were judged, and the model calls of the last hour. It is a
// views.View: it changes only by Apply. Make one with NewView.
type View struct {
	notes  *storedNotes
	judged map[string]bool
	calls  []time.Time // oldest first
}

var _ views.View = (*View)(nil)

// storedNotes are the notes as the view and its snapshot keep them.
type storedNotes struct {
	Version int       `json:"version"`
	Sealed  []byte    `json:"sealed"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// NewView returns an empty view.
func NewView() *View { return &View{judged: make(map[string]bool)} }

// Apply changes the view by one event. Any type of event but this package's
// and a blocker's answer leaves it as it was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case blocker.AnsweredType:
		delete(v.judged, e.Subject) // it is never open again
	case NotesType:
		d, by, err := readNotes(e)
		if err != nil {
			return err
		}
		if last := v.version(); d.Version != last+1 {
			return malformedf(e, "version %d after %d", d.Version, last)
		}
		v.notes = &storedNotes{Version: d.Version, Sealed: d.Sealed, By: by, At: e.Time.UTC()}
	case JudgedType:
		d, err := readJudged(e)
		if err != nil {
			return err
		}
		for _, id := range d.Blockers {
			v.judged[id] = true
		}
		for range d.Calls {
			v.calls = append(v.calls, e.Time.UTC())
		}
		v.calls = slices.DeleteFunc(v.calls, func(t time.Time) bool { return !t.After(e.Time.Add(-callsKept)) })
	}
	return nil
}

// version is the number of the notes there are, 0 for none.
func (v *View) version() int {
	if v.notes == nil {
		return 0
	}
	return v.notes.Version
}

// callsSince counts the model calls after at, which is at most callsKept
// ago.
func (v *View) callsSince(at time.Time) int {
	n := 0
	for _, t := range v.calls {
		if t.After(at) {
			n++
		}
	}
	return n
}

type viewSnapshot struct {
	Notes  *storedNotes `json:"notes,omitempty"`
	Judged []string     `json:"judged"`
	Calls  []time.Time  `json:"calls"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	return json.Marshal(viewSnapshot{Notes: v.notes, Judged: slices.Sorted(maps.Keys(v.judged)), Calls: v.calls})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap viewSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("judgment: restore: %w", err)
	}
	v.notes, v.calls, v.judged = snap.Notes, snap.Calls, make(map[string]bool, len(snap.Judged))
	for _, id := range snap.Judged {
		v.judged[id] = true
	}
	return nil
}
