package httptransport

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// Rules is what the pages use of *rules.Service.
type Rules interface {
	List(ctx context.Context, c eventlog.CustomerID) ([]rules.Stored, error)
	Propose(ctx context.Context, by role.Identity, c eventlog.CustomerID, rs []rules.Rule) (int, error)
	Confirm(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Reject(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Rollback(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Remove(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string) error
}

var _ Rules = (*rules.Service)(nil)

// rulesPage is a customer's rules: the versions that wait for a person, the
// ones in force, and the ones that stopped because people overruled them.
type rulesPage struct {
	Waiting, InForce, Dropped []ruleRow
	// Token is the session's form token; Add is where the form that puts a
	// rule file in posts, "" for one who may not.
	Token, Add string
	// File is what was written, and Error why it was refused, when the form
	// is shown again.
	File, Error string
}

// ruleRow is one version of a rule.
type ruleRow struct {
	ID, Kind, Repo, Answer, Reason string
	Options                        []string
	// Language and Policy are what chooses the answer instead, and Answer is
	// then empty.
	Language, Policy string
	N                int
	// By is who proposed it, "" for the broker, from the answers to the
	// blockers From.
	By          string
	From        []blockerLink
	Proposed    *stamp
	ConfirmedBy string
	Confirmed   *stamp
	Overruled   int
	// Now is what the version in force answers, beside one that waits to
	// take its place, and Before what the version before it answers.
	Now, Before string
	BeforeN     int
	// Where the row's forms post, "" for one the reader may not use.
	Confirm, Reject, Remove, Rollback string
}

// blockerLink is a blocker a rule comes from, with its question, which is ""
// when it cannot be read.
type blockerLink struct{ ID, Href, Question string }

func rulesHref(c eventlog.CustomerID, more ...string) string {
	return "/board/rules" + strings.Join(more, "") + "?" + url.Values{"customer": {string(c)}}.Encode()
}

// rulesOf returns the customer the request names, once it is known and the
// broker keeps rules.
func (b *board) rulesOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	c, ok := b.customerOf(w, r)
	if ok && b.Rules == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no rules.")
		return "", false
	}
	return c, ok
}

// showRules shows a customer's rules, with the forms the reader may use.
func (b *board) showRules(w http.ResponseWriter, r *http.Request) {
	if c, ok := b.rulesOf(w, r); ok {
		b.renderRules(w, r, http.StatusOK, c, "", "")
	}
}

func (b *board) renderRules(w http.ResponseWriter, r *http.Request, status int, c eventlog.CustomerID, file, problem string) {
	have, err := b.Rules.List(r.Context(), c)
	if err != nil {
		b.failRules(w, r, c, err)
		return
	}
	id, _ := role.FromContext(r.Context())
	sess, _ := oidc.SessionFrom(r.Context())
	_, _, err = answer.ForPerson(id, blocker.LevelA, b.now(), 0)
	mayConfirm := err == nil
	mayPropose := role.Allows(id, role.Manage) || role.MayAnswer(id, role.LevelA)
	p := rulesPage{Token: sess.FormToken, File: file, Error: problem}
	if mayPropose {
		p.Add = rulesHref(c)
	}
	for _, st := range have {
		do := func(what string, may bool) string {
			if !may {
				return ""
			}
			return rulesHref(c, "/", url.PathEscape(st.ID), "/", what)
		}
		back := func(row ruleRow) ruleRow {
			if st.Before != nil {
				row.Before, row.BeforeN, row.Rollback = answerOf(st.Before.Rule), st.Before.N, do("rollback", mayConfirm)
			}
			row.Remove = do("remove", mayPropose)
			return row
		}
		if v := st.Waiting; v != nil {
			row := rowOf(c, st.ID, v)
			b.readQuestions(r.Context(), c, row.From)
			if st.InForce != nil {
				row.Now = answerOf(st.InForce.Rule)
			}
			row.Confirm, row.Reject = do("confirm", mayConfirm), do("reject", mayPropose)
			p.Waiting = append(p.Waiting, row)
		}
		if st.InForce != nil {
			p.InForce = append(p.InForce, back(rowOf(c, st.ID, st.InForce)))
		}
		if st.Dropped != nil {
			p.Dropped = append(p.Dropped, back(rowOf(c, st.ID, st.Dropped)))
		}
	}
	b.render(w, r, status, "rules", view{Title: "Rules", Customer: c, Page: p})
}

// readQuestions fills in the questions of customer c's blockers from. One it
// cannot read is logged and stays a link alone, so that the rule can still be
// decided.
func (b *board) readQuestions(ctx context.Context, c eventlog.CustomerID, from []blockerLink) {
	if b.Blockers == nil {
		return
	}
	for i := range from {
		bl, _, err := b.Blockers.Blocker(ctx, c, from[i].ID)
		if err != nil {
			b.log.WarnContext(ctx, "a rule's blocker not read", "blocker", from[i].ID, "err", err)
			continue
		}
		from[i].Question = bl.Question
	}
}

// answerOf says what r answers, in a few words.
func answerOf(r rules.Rule) string {
	if r.Policy != nil {
		return "what its " + r.Policy.Language + " policy chooses"
	}
	return r.Answer
}

func rowOf(c eventlog.CustomerID, id string, v *rules.Version) ruleRow {
	row := ruleRow{ID: id, Kind: v.Rule.Kind, Repo: v.Rule.Repo, Options: v.Rule.Options, Answer: v.Rule.Answer, Reason: v.Rule.Reason,
		N: v.N, By: v.ProposedBy, Proposed: stampOf(v.ProposedAt), ConfirmedBy: v.ConfirmedBy, Confirmed: stampOf(v.ConfirmedAt),
		Overruled: v.Reversed}
	if p := v.Rule.Policy; p != nil {
		row.Language, row.Policy = p.Language, p.Text
	}
	for _, bl := range v.Answers {
		row.From = append(row.From, blockerLink{ID: bl, Href: blockerHref(c, bl)})
	}
	return row
}

// addRules proposes the rules of the file the form posts. They wait to be
// confirmed.
func (b *board) addRules(w http.ResponseWriter, r *http.Request) {
	if !b.fromBoard(w, r) {
		return
	}
	c, ok := b.rulesOf(w, r)
	if !ok {
		return
	}
	file := r.PostFormValue("file")
	rs, err := rules.ParseFile([]byte(file))
	if err == nil {
		id, _ := role.FromContext(r.Context())
		_, err = b.Rules.Propose(r.Context(), id, c, rs)
	}
	switch {
	case errors.Is(err, rules.ErrInvalid):
		b.renderRules(w, r, http.StatusBadRequest, c, file, err.Error())
	case err != nil:
		b.failRules(w, r, c, err)
	default:
		http.Redirect(w, r, rulesHref(c), http.StatusSeeOther)
	}
}

func (b *board) confirmRule(w http.ResponseWriter, r *http.Request) {
	b.decideRule(w, r, Rules.Confirm)
}
func (b *board) rejectRule(w http.ResponseWriter, r *http.Request) { b.decideRule(w, r, Rules.Reject) }
func (b *board) rollbackRule(w http.ResponseWriter, r *http.Request) {
	b.decideRule(w, r, Rules.Rollback)
}

func (b *board) removeRule(w http.ResponseWriter, r *http.Request) {
	b.decideRule(w, r, func(rs Rules, ctx context.Context, who role.Identity, c eventlog.CustomerID, id string, _ int) error {
		return rs.Remove(ctx, who, c, id)
	})
}

// decideRule records what the signed-in person decided about the rule the
// path names and the version the form posts, the one they read, and goes
// back to the rules. The service checks that they may.
func (b *board) decideRule(w http.ResponseWriter, r *http.Request, do func(Rules, context.Context, role.Identity, eventlog.CustomerID, string, int) error) {
	if !b.fromBoard(w, r) {
		return
	}
	c, ok := b.rulesOf(w, r)
	if !ok {
		return
	}
	// A number that is none names no version, so it is refused as one that
	// no longer waits.
	n, _ := strconv.Atoi(r.PostFormValue("version"))
	who, _ := role.FromContext(r.Context())
	if err := do(b.Rules, r.Context(), who, c, r.PathValue("id"), n); err != nil {
		b.failRules(w, r, c, err)
		return
	}
	http.Redirect(w, r, rulesHref(c), http.StatusSeeOther)
}

func (b *board) failRules(w http.ResponseWriter, r *http.Request, c eventlog.CustomerID, err error) {
	switch {
	case errors.Is(err, rules.ErrForbidden):
		b.fail(w, r, http.StatusForbidden, "You may not do this. An operator who may answer blockers of level A, and is no admin, "+
			"puts a rule in force; an admin may also propose, reject and remove one.")
	case errors.Is(err, rules.ErrNotFound):
		b.fail(w, r, http.StatusNotFound, "No such rule.")
	case errors.Is(err, rules.ErrNotWaiting), errors.Is(err, rules.ErrNotBefore):
		b.fail(w, r, http.StatusConflict, "The rule changed since the page was opened: open the rules again to see it as it is now.")
	case errors.Is(err, sealing.ErrKeyDestroyed):
		b.fail(w, r, http.StatusGone, "This customer's rules can no longer be read: their key was destroyed.")
	default:
		b.internal(w, r, "rules not read or changed", err)
	}
}
