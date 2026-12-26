package judgment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/mask"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// MaxNotesLen is the longest the notes may be, in characters.
const MaxNotesLen = 20_000

var (
	// ErrForbidden is returned to someone who may not write the notes.
	ErrForbidden = errors.New("judgment: not allowed")
	// ErrInvalid is returned for notes that are too long or not text.
	ErrInvalid = errors.New("judgment: invalid notes")
	// ErrChanged is returned when someone else changed the notes since the
	// writer read them.
	ErrChanged = errors.New("judgment: the notes changed meanwhile")
)

// Notes are what a customer's people wrote for the judgment agent. Version
// 0 is none yet.
type Notes struct {
	Version int
	Text    string
	By      string
	At      time.Time
}

// NotesService keeps each customer's notes in its log, sealed. It is safe
// for concurrent use.
type NotesService struct {
	logs  *views.Logs[*View]
	keys  blocker.Keys
	clock func() time.Time
}

// NewNotesService returns a NotesService on store that seals with keys. A
// nil clock means time.Now.
func NewNotesService(store eventlog.Store, keys blocker.Keys, clock func() time.Time) *NotesService {
	if clock == nil {
		clock = time.Now
	}
	return &NotesService{logs: views.NewLogs(store, NewView), keys: keys, clock: clock}
}

// Read returns customer c's notes as they stand, with no text when it was
// removed.
func (s *NotesService) Read(ctx context.Context, c eventlog.CustomerID) (Notes, error) {
	var at *storedNotes
	if err := s.logs.Read(ctx, c, func(v *View) error { at = v.notes; return nil }); err != nil {
		return Notes{}, fmt.Errorf("judgment: read the notes: %w", err)
	}
	if at == nil {
		return Notes{}, nil
	}
	plain, err := s.keys.Decrypt(ctx, c, recordOf(at.Version), at.Sealed, binding(at.Version))
	if errors.Is(err, sealing.ErrRecordRemoved) {
		return Notes{Version: at.Version, By: at.By, At: at.At}, nil
	}
	if err != nil {
		return Notes{}, fmt.Errorf("judgment: open the notes: %w", err)
	}
	return Notes{Version: at.Version, Text: string(plain), By: at.By, At: at.At}, nil
}

// Write records text as customer c's notes, in place of version last, the
// ones that by read before (0 for none): ErrChanged if there are newer ones.
// Secrets in it are masked. The notes steer answers up to the highest level
// the judgment agent may give, so only a person who may answer that level
// writes them (ErrForbidden). Notes that say what the last ones do are not
// recorded again.
func (s *NotesService) Write(ctx context.Context, by role.Identity, c eventlog.CustomerID, last int, text string) error {
	if _, _, err := answer.ForPerson(by, MaxLevel, s.clock(), 0); err != nil {
		return fmt.Errorf("%w: only a person who may answer level %s writes the notes: %w", ErrForbidden, MaxLevel, err)
	}
	text = mask.Mask(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")))
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > MaxNotesLen {
		return fmt.Errorf("%w: they are not UTF-8 text, or over %d characters", ErrInvalid, MaxNotesLen)
	}
	have, err := s.Read(ctx, c)
	if err != nil {
		return err
	}
	if have.Version == last && have.Text == text {
		return nil
	}
	err = s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		if v.version() != last {
			return nil, views.Refusal(ErrChanged)
		}
		sealed, err := s.keys.Encrypt(ctx, c, recordOf(last+1), []byte(text), binding(last+1))
		if err != nil {
			return nil, fmt.Errorf("seal: %w", err)
		}
		e, err := newEvent(c, NotesType, personActor+by.Name, notesData{Version: last + 1, Sealed: sealed}, s.clock().Truncate(time.Second))
		if err != nil {
			return nil, err
		}
		return []eventlog.Event{e}, nil
	})
	if errors.Is(err, ErrChanged) {
		return err
	}
	if err != nil {
		return fmt.Errorf("judgment: write the notes: %w", err)
	}
	return nil
}

// binding ties sealed notes to their version, so they open as no other.
// recordOf is the id that version's text is removed by.
func recordOf(version int) string { return fmt.Sprintf("notes-%d", version) }

func binding(version int) []byte { return fmt.Appendf(nil, "%s/%d", NotesType, version) }
