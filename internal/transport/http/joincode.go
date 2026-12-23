package httptransport

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/join"
)

// Joins is what the pages use of *join.Service.
type Joins interface {
	MakeCode(ctx context.Context, c eventlog.CustomerID, actor, name string) (string, time.Time, error)
}

// joinPage is the form that makes a join code, and, once made, the code.
type joinPage struct {
	Action, Token, Machine, Error string
	// Code is the code made, shown once, and Expires when it stops working.
	Code    string
	Expires *stamp
}

func joinHref(c eventlog.CustomerID) string {
	return "/board/machines/join?" + url.Values{"customer": {string(c)}}.Encode()
}

// joinForm shows an admin the form that makes a join code for one of a
// customer's machines.
func (b *board) joinForm(w http.ResponseWriter, r *http.Request) {
	c, ok := b.joinsOf(w, r)
	if !ok {
		return
	}
	sess, _ := oidc.SessionFrom(r.Context())
	b.renderJoin(w, r, http.StatusOK, c, joinPage{Token: sess.FormToken})
}

// makeJoinCode makes the code the form posts for, as the signed-in admin,
// once the post carries the session's form token, and shows it once.
func (b *board) makeJoinCode(w http.ResponseWriter, r *http.Request) {
	sess, _ := oidc.SessionFrom(r.Context())
	sent := r.PostFormValue("token")
	if sess.FormToken == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(sess.FormToken)) != 1 {
		b.fail(w, r, http.StatusForbidden,
			"This form was not sent from the board, or is out of date: open it again and make the code from there.")
		return
	}
	c, ok := b.joinsOf(w, r)
	if !ok {
		return
	}
	id, _ := role.FromContext(r.Context())
	in := joinPage{Token: sess.FormToken, Machine: r.PostFormValue("machine")}
	code, expires, err := b.Joins.MakeCode(r.Context(), c, "person:"+id.Name, in.Machine)
	switch {
	case errors.Is(err, join.ErrInvalid):
		in.Error = "The machine's name must be 1 to 63 lower-case letters, digits and dashes."
		b.renderJoin(w, r, http.StatusBadRequest, c, in)
	case err != nil:
		b.internal(w, r, "join code not made", err)
	default:
		in.Code, in.Expires = code, stampOf(expires)
		b.renderJoin(w, r, http.StatusOK, c, in)
	}
}

// joinsOf returns the customer the request names, once this broker
// serves machines and knows the customer.
func (b *board) joinsOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	if b.Joins == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker serves no machines.")
		return "", false
	}
	return b.customerOf(w, r)
}

func (b *board) renderJoin(w http.ResponseWriter, r *http.Request, status int, c eventlog.CustomerID, p joinPage) {
	p.Action = joinHref(c)
	b.render(w, r, status, "join", view{Title: "Join a machine", Customer: c, Page: p})
}
