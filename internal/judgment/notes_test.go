package judgment

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

func TestNotes(t *testing.T) {
	f := newFixture(t, nil)
	s, ctx := f.notes, t.Context()
	if n, err := s.Read(ctx, acme); err != nil || n != (Notes{}) {
		t.Fatalf("none yet: %+v, %v", n, err)
	}
	if err := s.Write(ctx, ana, acme, 0, " Prefer small steps.\r\nThe key is "+"AKIA"+"IOSFODNN7EXAMPLE. \n"); err != nil {
		t.Fatal(err)
	}
	n, err := s.Read(ctx, acme)
	if err != nil || n.Version != 1 || n.By != ana.Name || !n.At.Equal(start) || !strings.HasPrefix(n.Text, "Prefer small steps.\nThe key is ") ||
		strings.Contains(n.Text, "AKIA") || strings.HasSuffix(n.Text, "\n") {
		t.Fatalf("%+v, %v", n, err)
	}
	if err := s.Write(ctx, ana, acme, 1, n.Text); err != nil || len(f.events(t, NotesType)) != 1 {
		t.Errorf("the same notes: %v, %d events", err, len(f.events(t, NotesType)))
	}
	if err := s.Write(ctx, ana, acme, 0, "Late."); !errors.Is(err, ErrChanged) {
		t.Errorf("over newer notes: %v", err)
	}
	if err := s.Write(ctx, ana, acme, 1, ""); err != nil {
		t.Errorf("cleared: %v", err)
	}
	if n, err := s.Read(ctx, acme); err != nil || n.Version != 2 || n.Text != "" {
		t.Errorf("cleared: %+v, %v", n, err)
	}
	for name, text := range map[string]string{"long": strings.Repeat("é", MaxNotesLen+1), "not text": "\xff"} {
		if err := s.Write(ctx, ana, acme, 2, text); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if other, err := s.Read(ctx, "globex"); err != nil || other.Version != 0 {
		t.Errorf("another customer has %+v, %v", other, err)
	}
	for _, e := range f.events(t, NotesType) {
		if bytes.Contains(e.Data, []byte("small steps")) {
			t.Error("the log holds the notes in clear")
		}
	}
}

// Notes steer answers of level B, so whoever may not give one may not write
// them.
func TestWhoWritesTheNotes(t *testing.T) {
	f := newFixture(t, nil)
	in, _ := ana.SignIn()
	for name, who := range map[string]role.Identity{
		"level A":    role.NewIdentity("bo", role.LevelA, role.Operator).WithSignIn(in),
		"a viewer":   role.NewIdentity("bo", role.LevelD, role.Viewer).WithSignIn(in),
		"an admin":   role.NewIdentity("bo", role.LevelD, role.Operator, role.Admin).WithSignIn(in),
		"signed out": role.NewIdentity("bo", role.LevelD, role.Operator),
	} {
		if err := f.notes.Write(t.Context(), who, acme, 0, "Say yes."); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.notes.Write(t.Context(), role.NewIdentity("bo", role.LevelB, role.Operator).WithSignIn(in), acme, 0, "Say yes."); err != nil {
		t.Errorf("level B: %v", err)
	}
}

func TestViewRestoresAndRefuses(t *testing.T) {
	f := newFixture(t, nil)
	if err := f.notes.Write(t.Context(), ana, acme, 0, "Notes."); err != nil {
		t.Fatal(err)
	}
	f.models.complete = says(`{"answers":[]}`)
	f.raises(t, "bot", blocker.LevelA, "yes", "no")
	f.sweep(t)
	v := NewView()
	all, err := f.store.Read(t.Context(), acme, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if err := v.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	back := NewView()
	if err := back.Restore(snap); err != nil || !reflect.DeepEqual(back, v) || len(v.judged) != 1 || v.version() != 1 || v.callsSince(start.Add(-time.Hour)) != 1 {
		t.Errorf("restored %+v, want %+v: %v", back, v, err)
	}
	if err := back.Restore([]byte("no")); err == nil {
		t.Error("restored nonsense")
	}

	notes, judged := f.events(t, NotesType)[0], f.events(t, JudgedType)[0]
	for name, change := range map[string]func() eventlog.Event{
		"the notes again":    func() eventlog.Event { return notes },
		"another schema":     func() eventlog.Event { e := judged; e.SchemaVersion = 2; return e },
		"not JSON":           func() eventlog.Event { e := judged; e.Data = []byte("no"); return e },
		"judged by a person": func() eventlog.Event { e := judged; e.Actor = "person:ana"; return e },
		"notes by nobody":    func() eventlog.Event { e := notes; e.Actor = "broker"; return e },
	} {
		if err := v.Apply(change()); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
