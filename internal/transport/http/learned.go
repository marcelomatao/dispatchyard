package httptransport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/learning"
)

// Learned is what the pages use of *learned.Service.
type Learned interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*learned.View)) error
	RollBack(ctx context.Context, by role.Identity, c eventlog.CustomerID, loop string, of []string, n int) error
}

var _ Learned = (*learned.Service)(nil)

// learnedPage is what the broker learned from one customer's log.
type learnedPage struct {
	Loops []loopRows
	// RollBack is where the forms that put a version back post, "" for one
	// who may not, and Token the session's form token.
	RollBack, Token string
}

type loopRows struct {
	Name string
	Rows []learnedRow
}

// learnedRow is one learned value.
type learnedRow struct {
	ID, Loop string
	Of       []string
	// Key is Of as JSON, which the form sends: a browser changes the line
	// breaks of a field, and JSON has none.
	Key string
	// Value is the version in force, in words, "" with none; Version, Runs,
	// Why and At are its own, and Weak is one with few runs behind it.
	Value, Why    string
	Version, Runs int
	At            *stamp
	Weak, Used    bool
	// HasBefore is whether there is a version to go back to, and Before what
	// it is.
	HasBefore    bool
	Before       string
	RolledBackBy string
	RolledBackAt *stamp
}

func learnedHref(c eventlog.CustomerID, more string) string {
	return "/board/learned" + more + "?" + url.Values{"customer": {string(c)}}.Encode()
}

// learnedOf returns the customer the request names, once it is known and
// the broker learns.
func (b *board) learnedOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	c, ok := b.customerOf(w, r)
	if ok && b.Learned == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no event log to learn from.")
		return "", false
	}
	return c, ok
}

// showLearned shows every value learned from a customer's log, with how much
// stands behind it.
func (b *board) showLearned(w http.ResponseWriter, r *http.Request) {
	c, ok := b.learnedOf(w, r)
	if !ok {
		return
	}
	var all []learned.Learned
	if err := b.Learned.Read(r.Context(), c, func(v *learned.View) { all = v.All() }); err != nil {
		b.internal(w, r, "learned values not read", err)
		return
	}
	id, _ := role.FromContext(r.Context())
	sess, _ := oidc.SessionFrom(r.Context())
	p := learnedPage{Token: sess.FormToken}
	if id.Has(role.Admin) {
		p.RollBack = learnedHref(c, "/rollback")
	}
	for i, l := range all {
		key, err := json.Marshal(l.Of)
		if err != nil {
			b.internal(w, r, "learned values not shown", err)
			return
		}
		if len(p.Loops) == 0 || p.Loops[len(p.Loops)-1].Name != l.Loop {
			p.Loops = append(p.Loops, loopRows{Name: l.Loop})
		}
		row := learnedRow{ID: "learned-" + strconv.Itoa(i+1), Loop: l.Loop, Of: l.Of, Key: string(key), RolledBackBy: l.RolledBackBy, RolledBackAt: stampOf(l.RolledBackAt),
			Used: b.LearnedUsed != nil && b.LearnedUsed(l.Loop, l.Of)}
		if v, ok := l.Now(); ok {
			row.Value, row.Why, row.Version, row.Runs, row.At = learning.Describe(l.Loop, v), v.Why, v.Version, v.Runs, stampOf(v.At)
			row.Weak = v.Runs < learning.FewRuns
		}
		if n := len(l.Values); n > 1 {
			row.HasBefore, row.Before = true, learning.Describe(l.Loop, l.Values[n-2])
		}
		last := &p.Loops[len(p.Loops)-1]
		last.Rows = append(last.Rows, row)
	}
	b.render(w, r, http.StatusOK, "learned", view{Title: "What the broker learned", Customer: c, Page: p})
}

// rollBackLearned puts the version before the one the form names back in
// force. The service checks that the signed-in person is an admin.
func (b *board) rollBackLearned(w http.ResponseWriter, r *http.Request) {
	if !b.fromBoard(w, r) {
		return
	}
	c, ok := b.learnedOf(w, r)
	if !ok {
		return
	}
	who, _ := role.FromContext(r.Context())
	// A number or a key that is none names no version there is, so it is
	// refused as one that is not in force.
	var of []string
	n, err := strconv.Atoi(r.PostFormValue("version"))
	if err != nil || json.Unmarshal([]byte(r.PostFormValue("of")), &of) != nil {
		of, n = nil, -1
	}
	switch err := b.Learned.RollBack(r.Context(), who, c, r.PostFormValue("loop"), of, n); {
	case errors.Is(err, learned.ErrForbidden):
		b.fail(w, r, http.StatusForbidden, "Only an admin rolls back what the broker learned.")
	case errors.Is(err, learned.ErrNotNow):
		b.fail(w, r, http.StatusConflict, "That version is not in force any more: open the page again to see what is.")
	case err != nil:
		b.internal(w, r, "learned value not rolled back", err)
	default:
		http.Redirect(w, r, learnedHref(c, ""), http.StatusSeeOther)
	}
}
