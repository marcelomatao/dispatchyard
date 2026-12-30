package httptransport

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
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
	ID, Href, Action, Question, Level, Repo string
	Options                                 []string
	// Token is the session's form token, which the post sends back.
	Token string
	// Option, Text and Reason are what was written, and Error why the
	// service refused it, when the form is shown again.
	Option, Text, Reason, Error string
	// Was is the answer that this one is to take the place of, on the form
	// that overrules one, and Seq its place in the log, which the post
	// sends back.
	Was *answerView
	Seq uint64
}

// formFor is what the form is for: answering a blocker, or putting an answer
// in place of the one it has.
type formFor struct {
	href func(eventlog.CustomerID, string) string
	// check reports whether s can take what the form gives, or answers the
	// request with why not.
	check func(b *board, w http.ResponseWriter, r *http.Request, s blocker.Status) bool
	// send records the answer.
	send func(b *board, r *http.Request, g answer.Given) error
}

var toAnswer = formFor{
	href: answerHref, check: (*board).checkOpen,
	send: func(b *board, r *http.Request, g answer.Given) error {
		_, err := b.Blockers.Answer(r.Context(), g)
		return err
	},
}

var toReverse = formFor{
	href: reverseHref, check: (*board).checkAnswered,
	send: func(b *board, r *http.Request, g answer.Given) error {
		// A number that is none names no answer, so it is refused as one
		// that is no longer the blocker's.
		seq, _ := strconv.ParseUint(r.PostFormValue("answer"), 10, 64)
		_, err := b.Blockers.Reverse(r.Context(), g, seq)
		return err
	},
}

// answerForm shows the form that answers one of a customer's blockers, to
// an operator whose roles let them answer its level, while it is open. For
// levels C and D, a sign-in older than the fresh sign-in window sends them
// to sign in again with max_age, and back here.
func (b *board) answerForm(w http.ResponseWriter, r *http.Request) { b.showForm(w, r, toAnswer) }

// reverseForm shows the form that overrules the answer to one of a
// customer's blockers, whoever gave it, to those answerForm lets answer it.
func (b *board) reverseForm(w http.ResponseWriter, r *http.Request) { b.showForm(w, r, toReverse) }

func (b *board) showForm(w http.ResponseWriter, r *http.Request, f formFor) {
	c, ok := b.blockersOf(w, r)
	if !ok {
		return
	}
	bl, s, ok := b.openBlocker(w, r, c, r.PathValue("id"))
	if !ok || !f.check(b, w, r, s) {
		return
	}
	if _, _, ok := b.answerer(w, r, f.href(c, s.ID), s); !ok {
		return
	}
	sess, _ := oidc.SessionFrom(r.Context())
	b.renderAnswer(w, r, f, http.StatusOK, c, bl, s, answerPage{Token: sess.FormToken})
}

// answer records the answer the form posts, as the signed-in person, once
// the post carries the session's form token, and goes back to the
// blocker's page. The token is checked before anything is read.
func (b *board) answer(w http.ResponseWriter, r *http.Request) { b.takeForm(w, r, toAnswer) }

// reverse records the answer the form posts in place of the one the blocker
// has, as answer does.
func (b *board) reverse(w http.ResponseWriter, r *http.Request) { b.takeForm(w, r, toReverse) }

func (b *board) takeForm(w http.ResponseWriter, r *http.Request, f formFor) {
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
	if !ok || !f.check(b, w, r, s) {
		return
	}
	by, signIn, ok := b.answerer(w, r, f.href(c, s.ID), s)
	if !ok {
		return
	}
	id, _ := role.FromContext(r.Context())
	in := answerPage{
		Token: sess.FormToken, Option: r.PostFormValue("option"), Text: r.PostFormValue("text"),
		Reason: r.PostFormValue("reason"),
	}
	err := f.send(b, r, answer.Given{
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
		b.renderAnswer(w, r, f, http.StatusBadRequest, c, bl, s, in)
	case errors.Is(err, answer.ErrSignInNeeded):
		http.Redirect(w, r, oidc.LoginURL(f.href(c, s.ID), b.freshSignIn()), http.StatusSeeOther)
	case errors.Is(err, answer.ErrNotAllowed):
		b.fail(w, r, http.StatusForbidden, "You may not answer a blocker of level "+s.Level.String()+".")
	case errors.Is(err, answer.ErrAnswered):
		b.fail(w, r, http.StatusConflict, "This blocker is answered already.")
	case errors.Is(err, answer.ErrReplaced):
		b.fail(w, r, http.StatusConflict, "This is no longer the blocker's answer: open the blocker again to see the one it has now.")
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

// checkAnswered reports whether s has an answer, or answers the request with
// why it cannot be overruled.
func (b *board) checkAnswered(w http.ResponseWriter, r *http.Request, s blocker.Status) bool {
	if s.AnswerSeq == 0 {
		b.fail(w, r, http.StatusConflict, "This blocker has no answer to overrule.")
		return false
	}
	return true
}

// answerer checks, with answer.ForPerson, that the signed-in person may
// answer s now, and returns who answers and how they signed in. Otherwise
// it answers the request: 403 for a level their roles do not reach, and a
// redirect to sign in again, with max_age, and to back after it, for a
// sign-in too old for the level.
func (b *board) answerer(w http.ResponseWriter, r *http.Request, back string, s blocker.Status,
) (answer.Answerer, answer.SignIn, bool) {
	id, _ := role.FromContext(r.Context())
	by, signIn, err := answer.ForPerson(id, s.Level, b.now(), b.FreshSignIn)
	switch {
	case errors.Is(err, answer.ErrNotAllowed):
		b.fail(w, r, http.StatusForbidden, "You may not answer a blocker of level "+s.Level.String()+".")
		return by, signIn, false
	case err != nil:
		http.Redirect(w, r, oidc.LoginURL(back, b.freshSignIn()), http.StatusSeeOther)
		return by, signIn, false
	}
	return by, signIn, true
}

// freshSignIn is how recent a sign-in must be to answer levels C and D.
func (b *board) freshSignIn() time.Duration {
	return cmp.Or(b.FreshSignIn, answer.DefaultFreshSignIn)
}

// renderAnswer shows the form f for customer c's blocker bl, with p's token
// and what was written.
func (b *board) renderAnswer(w http.ResponseWriter, r *http.Request, f formFor, status int, c eventlog.CustomerID,
	bl blocker.Blocker, s blocker.Status, p answerPage,
) {
	p.ID, p.Href, p.Action = bl.ID, blockerHref(c, bl.ID), f.href(c, bl.ID)
	p.Question, p.Level, p.Repo, p.Options = bl.Question, bl.Level.String(), bl.Repo, bl.Options
	title := "Answer blocker "
	if s.AnswerSeq != 0 {
		rec, err := b.Blockers.Recorded(r.Context(), c, s.ID)
		if err != nil {
			b.failErr(w, r, "answer not read", err)
			return
		}
		title, p.Was, p.Seq = "Overrule the answer to blocker ", answerViewOf(rec), s.AnswerSeq
	}
	b.render(w, r, status, "answer", view{Title: title + bl.ID, Customer: c, Page: p})
}
