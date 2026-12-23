package httptransport

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// keepLease records the signed-in operator's answer, for the owner, that
// a silent agent's step goes on and its lease is still held.
func (b *board) keepLease(w http.ResponseWriter, r *http.Request) { b.answerLease(w, r, "keep") }

// releaseLease records the signed-in operator's answer, for the owner,
// that a lease's room is handed back.
func (b *board) releaseLease(w http.ResponseWriter, r *http.Request) { b.answerLease(w, r, "release") }

// answerLease records one answer for the owner of the lease the path
// names, once the post carries the session's form token, and goes back to
// the leases page.
func (b *board) answerLease(w http.ResponseWriter, r *http.Request, what string) {
	sess, _ := oidc.SessionFrom(r.Context())
	sent := r.PostFormValue("token")
	if sess.FormToken == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(sess.FormToken)) != 1 {
		b.fail(w, r, http.StatusForbidden,
			"This form was not sent from the board, or is out of date: open the leases page again and answer from there.")
		return
	}
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Leases == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no leases.")
		return
	}
	who, _ := role.FromContext(r.Context())
	answer := b.Leases.Keep
	if what == "release" {
		answer = b.Leases.ReleaseFor
	}
	_, err := answer(r.Context(), c, "person:"+who.Name, r.PathValue("id"))
	switch {
	case errors.Is(err, lease.ErrNoLease):
		b.fail(w, r, http.StatusNotFound, "No such lease.")
	case errors.Is(err, lease.ErrInvalid), errors.Is(err, eventlog.ErrInvalid):
		b.fail(w, r, http.StatusBadRequest, "This answer cannot be recorded: your name as the board knows it is not one the log takes.")
	case errors.Is(err, lease.ErrMove):
		b.fail(w, r, http.StatusConflict, "The lease has moved on since the page was opened: its owner is no longer asked, or it is released.")
	case err != nil:
		b.internal(w, r, "owner's answer not recorded", err)
	default:
		http.Redirect(w, r, "/board/leases?"+url.Values{"customer": {string(c)}}.Encode(), http.StatusSeeOther)
	}
}
