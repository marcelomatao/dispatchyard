package httptransport

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// Notes is what the pages use of *judgment.NotesService.
type Notes interface {
	Read(ctx context.Context, c eventlog.CustomerID) (judgment.Notes, error)
	Write(ctx context.Context, by role.Identity, c eventlog.CustomerID, last int, text string) error
}

var _ Notes = (*judgment.NotesService)(nil)

// notesPage is what a customer's people wrote for the judgment agent, and,
// for one who may, the form that changes it.
type notesPage struct {
	Text, By string
	At       *stamp
	Version  int
	// Action is where the form posts, "" for one who may not write.
	Action, Token string
	Max           int
	// Error is why what was written was refused, when the form is shown
	// again with it.
	Error string
}

func notesHref(c eventlog.CustomerID) string {
	return "/board/notes?" + url.Values{"customer": {string(c)}}.Encode()
}

// notesOf returns the customer the request names, once it is known and the
// broker keeps notes.
func (b *board) notesOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	c, ok := b.customerOf(w, r)
	if ok && b.Notes == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no notes.")
		return "", false
	}
	return c, ok
}

// showNotes shows a customer's notes as they stand.
func (b *board) showNotes(w http.ResponseWriter, r *http.Request) {
	c, ok := b.notesOf(w, r)
	if !ok {
		return
	}
	n, err := b.Notes.Read(r.Context(), c)
	if err != nil {
		b.failNotes(w, r, err)
		return
	}
	b.renderNotes(w, r, http.StatusOK, c, notesPage{Text: n.Text, By: n.By, At: stampOf(n.At), Version: n.Version})
}

func (b *board) renderNotes(w http.ResponseWriter, r *http.Request, status int, c eventlog.CustomerID, p notesPage) {
	id, _ := role.FromContext(r.Context())
	if _, _, err := answer.ForPerson(id, judgment.MaxLevel, b.now(), 0); err == nil {
		sess, _ := oidc.SessionFrom(r.Context())
		p.Action, p.Token, p.Max = notesHref(c), sess.FormToken, judgment.MaxNotesLen
	}
	b.render(w, r, status, "notes", view{Title: "Notes for the judgment agent", Customer: c, Page: p})
}

// writeNotes records the notes the form posts, in place of the version it
// was opened with. The service checks that the signed-in person may.
func (b *board) writeNotes(w http.ResponseWriter, r *http.Request) {
	if !b.fromBoard(w, r) {
		return
	}
	c, ok := b.notesOf(w, r)
	if !ok {
		return
	}
	who, _ := role.FromContext(r.Context())
	text := r.PostFormValue("notes")
	// A number that is none is no version there is, so it is refused as
	// notes that changed.
	last, err := strconv.Atoi(r.PostFormValue("version"))
	if err != nil {
		last = -1
	}
	switch err := b.Notes.Write(r.Context(), who, c, last, text); {
	case errors.Is(err, judgment.ErrInvalid):
		b.renderNotes(w, r, http.StatusBadRequest, c, notesPage{Text: text, Version: last, Error: err.Error()})
	case err != nil:
		b.failNotes(w, r, err)
	default:
		http.Redirect(w, r, notesHref(c), http.StatusSeeOther)
	}
}

func (b *board) failNotes(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, judgment.ErrForbidden):
		b.fail(w, r, http.StatusForbidden, "Only an operator who may answer blockers of level "+judgment.MaxLevel.String()+
			", and is no admin, writes these notes: they steer answers up to that level.")
	case errors.Is(err, judgment.ErrChanged):
		b.fail(w, r, http.StatusConflict, "Someone changed the notes since you opened them. Go back to copy what you wrote, and open them again.")
	case errors.Is(err, sealing.ErrKeyDestroyed):
		b.fail(w, r, http.StatusGone, "These notes can no longer be read: the customer's texts were removed.")
	default:
		b.internal(w, r, "notes for the judgment agent", err)
	}
}

// fromBoard reports whether a post carries the session's form token, so the
// board made it, or answers it with 403.
func (b *board) fromBoard(w http.ResponseWriter, r *http.Request) bool {
	sess, _ := oidc.SessionFrom(r.Context())
	sent := r.PostFormValue("token")
	if sess.FormToken == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(sess.FormToken)) != 1 {
		b.fail(w, r, http.StatusForbidden, "This form was not sent from the board, or is out of date: open the page again and send it from there.")
		return false
	}
	return true
}
