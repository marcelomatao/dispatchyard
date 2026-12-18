package httptransport

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// answerPage is the form that answers one blocker.
type answerPage struct {
	ID, Href, Action, Question, Level string
	Options                           []string
	// Token is the session's form token, which the post sends back.
	Token string
	// Option, Text and Reason are what was written, and Error why the
	// service refused it, when the form is shown again.
	Option, Text, Reason, Error string
}

// answerForm shows the form that answers one of a customer's blockers, to
// an operator whose roles let them answer its level, while it is open. For
// levels C and D, a sign-in older than the fresh sign-in window sends them
// to sign in again with max_age, and back here.
func (b *board) answerForm(w http.ResponseWriter, r *http.Request) {
	c, ok := b.blockersOf(w, r)
	if !ok {
		return
	}
	bl, s, ok := b.openBlocker(w, r, c, r.PathValue("id"))
	if !ok || !b.checkOpen(w, r, s) {
		return
	}
	if _, _, ok := b.answerer(w, r, c, s); !ok {
		return
	}
	sess, _ := oidc.SessionFrom(r.Context())
	b.renderAnswer(w, r, http.StatusOK, c, bl, answerPage{Token: sess.FormToken})
}

// answer records the answer the form posts, as the signed-in person, once
// the post carries the session's form token, and goes back to the
// blocker's page. The token is checked before anything is read.
func (b *board) answer(w http.ResponseWriter, r *http.Request) {
	sess, _ := oidc.SessionFrom(r.Context())
	sent := r.PostFormValue("token")
	if sess.FormToken == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(sess.FormToken)) != 1 {
		b.fail(w, r, http.StatusForbidden,
			"This form was not sent from the board, or is out of date: open the blocker again and answer from there.")
		return
	}
	c, ok := b.blockersOf(w, r)
	if !ok {
		return
	}
	bl, s, ok := b.openBlocker(w, r, c, r.PathValue("id"))
	if !ok || !b.checkOpen(w, r, s) {
		return
	}
	by, signIn, ok := b.answerer(w, r, c, s)
	if !ok {
		return
	}
	id, _ := role.FromContext(r.Context())
	in := answerPage{
		Token: sess.FormToken, Option: r.PostFormValue("option"), Text: r.PostFormValue("text"),
		Reason: r.PostFormValue("reason"),
	}
	_, err := b.Blockers.Answer(r.Context(), answer.Given{
		Customer: c, BlockerID: s.ID, Option: in.Option, Text: in.Text, Reason: in.Reason,
		By: by, SignIn: signIn,
		// Checked again within the decision that records the answer, on
		// the blocker as the log holds it.
		Authorize: func(_ context.Context, bl blocker.Blocker) (answer.Answerer, error) {
			by, _, err := answer.ForPerson(id, bl.Level, b.now(), b.FreshSignIn)
			return by, err
		},
	})
	switch {
	case err == nil:
		http.Redirect(w, r, blockerHref(c, s.ID), http.StatusSeeOther)
	case errors.Is(err, answer.ErrInvalid):
		in.Error = err.Error()
		b.renderAnswer(w, r, http.StatusBadRequest, c, bl, in)
	case errors.Is(err, answer.ErrSignInNeeded):
		http.Redirect(w, r, oidc.LoginURL(answerHref(c, s.ID), b.freshSignIn()), http.StatusSeeOther)
	case errors.Is(err, answer.ErrNotAllowed):
		b.fail(w, r, http.StatusForbidden, "You may not answer a blocker of level "+s.Level.String()+".")
	case errors.Is(err, answer.ErrAnswered):
		b.fail(w, r, http.StatusConflict, "This blocker is answered already.")
	case errors.Is(err, answer.ErrPastDeadline):
		b.fail(w, r, http.StatusConflict, "This blocker's deadline has passed; it can no longer be answered.")
	case errors.Is(err, answer.ErrNoSigner), errors.Is(err, sealing.ErrKeyDestroyed):
		b.fail(w, r, http.StatusServiceUnavailable, "This broker cannot record answers for this customer.")
	default:
		b.failErr(w, r, "answer not recorded", err)
	}
}

// checkOpen reports whether s can still be answered, or answers the
// request with why not.
func (b *board) checkOpen(w http.ResponseWriter, r *http.Request, s blocker.Status) bool {
	switch stateOf(s, b.now()) {
	case stateAnswered:
		b.fail(w, r, http.StatusConflict, "This blocker is answered already.")
		return false
	case statePastDeadline:
		b.fail(w, r, http.StatusConflict, "This blocker's deadline has passed; it can no longer be answered.")
		return false
	}
	return true
}

// answerer checks, with answer.ForPerson, that the signed-in person may
// answer s now, and returns who answers and how they signed in. Otherwise
// it answers the request: 403 for a level their roles do not reach, and a
// redirect to sign in again, with max_age, and back to the form for a
// sign-in too old for the level.
func (b *board) answerer(w http.ResponseWriter, r *http.Request, c eventlog.CustomerID, s blocker.Status,
) (answer.Answerer, answer.SignIn, bool) {
	id, _ := role.FromContext(r.Context())
	by, signIn, err := answer.ForPerson(id, s.Level, b.now(), b.FreshSignIn)
	switch {
	case errors.Is(err, answer.ErrNotAllowed):
		b.fail(w, r, http.StatusForbidden, "You may not answer a blocker of level "+s.Level.String()+".")
		return by, signIn, false
	case err != nil:
		http.Redirect(w, r, oidc.LoginURL(answerHref(c, s.ID), b.freshSignIn()), http.StatusSeeOther)
		return by, signIn, false
	}
	return by, signIn, true
}

// freshSignIn is how recent a sign-in must be to answer levels C and D.
func (b *board) freshSignIn() time.Duration {
	return cmp.Or(b.FreshSignIn, answer.DefaultFreshSignIn)
}

// renderAnswer shows the form for customer c's blocker bl, with p's token
// and what was written.
func (b *board) renderAnswer(w http.ResponseWriter, r *http.Request, status int, c eventlog.CustomerID,
	bl blocker.Blocker, p answerPage,
) {
	p.ID, p.Href, p.Action = bl.ID, blockerHref(c, bl.ID), answerHref(c, bl.ID)
	p.Question, p.Level, p.Options = bl.Question, bl.Level.String(), bl.Options
	b.render(w, r, status, "answer", view{Title: "Answer blocker " + bl.ID, Customer: c, Page: p})
}
