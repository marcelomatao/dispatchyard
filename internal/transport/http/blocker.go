package httptransport

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// evidenceItem is one piece of a blocker's evidence, as the page shows it:
// its text and source are plain text, never links.
type evidenceItem struct {
	SeenAt       *stamp
	Text, Source string
}

// answerView is a recorded answer as the page shows it.
type answerView struct {
	Option, Text, Reason, By, Kind, Method, KeyID string
	SignedIn, Answered, Expires                   *stamp
}

// blockerPage is one blocker, opened.
type blockerPage struct {
	blockerRow
	SessionID, HoldsUp, Kind, Repo string
	Options                        []string
	Evidence                       []evidenceItem
	Answer                         *answerView
	// AnswerHref is the answer form's address, set when the person may
	// answer the blocker now, and ReverseHref the address of the form that
	// overrules its answer, set when they may do that.
	AnswerHref, ReverseHref string
	// Reversals is how many times a person has overruled an answer to it.
	Reversals int
}

// blocker shows one of a customer's blockers, opened, with its answer
// when it has one, and a link to the answer form for a person whose roles
// let them answer it while it is open.
func (b *board) blocker(w http.ResponseWriter, r *http.Request) {
	c, ok := b.blockersOf(w, r)
	if !ok {
		return
	}
	bl, s, ok := b.openBlocker(w, r, c, r.PathValue("id"))
	if !ok {
		return
	}
	now := b.now()
	out := blockerPage{
		blockerRow: blockerRow{
			ID: s.ID, Agent: s.Agent, Level: s.Level.String(), Question: bl.Question, State: stateOf(s, now),
			Raised: stampOf(s.RaisedAt), Deadline: stampOf(s.Deadline),
		},
		SessionID: s.SessionID, HoldsUp: bl.HoldsUp, Kind: bl.Kind, Repo: bl.Repo, Options: bl.Options, Reversals: s.Reversals,
	}
	for _, e := range bl.Evidence {
		out.Evidence = append(out.Evidence, evidenceItem{SeenAt: stampOf(e.SeenAt), Text: e.Text, Source: e.Source})
	}
	if s.AnswerSeq != 0 {
		rec, err := b.Blockers.Recorded(r.Context(), c, s.ID)
		if err != nil {
			b.failErr(w, r, "answer not read", err)
			return
		}
		out.Answer = answerViewOf(rec)
	}
	id, _ := role.FromContext(r.Context())
	if role.MayAnswer(id, role.Level(s.Level)) {
		switch out.State {
		case stateOpen:
			out.AnswerHref = answerHref(c, s.ID)
		case stateAnswered:
			out.ReverseHref = reverseHref(c, s.ID)
		}
	}
	b.render(w, r, http.StatusOK, "blocker", view{Title: "Blocker " + s.ID, Customer: c, Page: out})
}

func answerViewOf(rec answer.Recorded) *answerView {
	a := rec.Answer
	return &answerView{
		Option: a.Option, Text: a.Text, Reason: rec.Reason, By: a.By.Name, Kind: a.By.Kind.String(),
		Method: a.SignIn.Method.String(), KeyID: a.KeyID, SignedIn: stampOf(a.SignIn.At),
		Answered: stampOf(a.AnsweredAt), Expires: stampOf(a.ExpiresAt),
	}
}

// openBlocker returns customer c's blocker id, opened, or answers the
// request itself and returns false.
func (b *board) openBlocker(w http.ResponseWriter, r *http.Request, c eventlog.CustomerID, id string,
) (blocker.Blocker, blocker.Status, bool) {
	bl, s, err := b.Blockers.Blocker(r.Context(), c, id)
	if err != nil {
		b.failErr(w, r, "blocker not opened", err)
		return blocker.Blocker{}, blocker.Status{}, false
	}
	return bl, s, true
}

// failErr answers with the page the domain's error err calls for, and
// logs one it does not name, as what, since it may describe the server.
func (b *board) failErr(w http.ResponseWriter, r *http.Request, what string, err error) {
	switch {
	case errors.Is(err, answer.ErrNoBlocker):
		b.fail(w, r, http.StatusNotFound, "No such blocker.")
	case errors.Is(err, sealing.ErrKeyDestroyed):
		b.fail(w, r, http.StatusGone, "This blocker can no longer be opened: its text was removed.")
	default:
		b.internal(w, r, what, err)
	}
}

// answerHref is the address of the form that answers customer c's
// blocker id.
func answerHref(c eventlog.CustomerID, id string) string {
	return "/board/blockers/" + url.PathEscape(id) + "/answer?" + url.Values{"customer": {string(c)}}.Encode()
}

// reverseHref is the address of the form that overrules the answer to
// customer c's blocker id.
func reverseHref(c eventlog.CustomerID, id string) string {
	return "/board/blockers/" + url.PathEscape(id) + "/reverse?" + url.Values{"customer": {string(c)}}.Encode()
}
