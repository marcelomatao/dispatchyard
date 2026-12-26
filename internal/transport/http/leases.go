package httptransport

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// Leases is what the pages use of *lease.Service.
type Leases interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*lease.View)) error
	Keep(ctx context.Context, c eventlog.CustomerID, actor, id string, may func(lease.Lease) bool) (lease.Lease, error)
	ReleaseFor(ctx context.Context, c eventlog.CustomerID, actor, id string, may func(lease.Lease) bool) (lease.Lease, error)
}

var _ Leases = (*lease.Service)(nil)

// releasedShown is how many released leases the page shows, the latest
// first.
const releasedShown = 50

// leaseRow is one lease as the page shows it.
type leaseRow struct {
	ID, Agent, Owner, Kind, Urgency, Repo, Command, State string
	// Place is a queued step's place in the queue, from 1.
	Place int
	// Why is why it waits, was taken back or was released.
	Why string
	// Holds is the machine or model account it holds.
	Holds string
	// Asked is what its owner is asked, until answered.
	Asked string
	// MayAnswer is whether the person viewing may answer for its owner.
	MayAnswer              bool
	Requested, Moved, Asks *stamp
	// Change is the size of the change its step claimed at release.
	Change string
	// Review says that a person should review the change, for one far larger
	// than usual.
	Review string
}

// changeRow is one kind of step's change size, per commit.
type changeRow struct {
	Kind, Mean, Median string
	Releases, Commits  uint64
}

// leasesPage is a customer's queue, the leases that hold room, the latest
// released, and the size of the changes their steps made.
type leasesPage struct {
	Customer eventlog.CustomerID
	// Token is the person's form token, which the owner's answers post.
	Token    string
	Queue    []leaseRow
	Holding  []leaseRow
	Released []leaseRow
	// Older is how many released leases, released longer ago, are not
	// shown.
	Older   int
	Changes []changeRow
}

// leases shows customer c's leases: the queue in order, with each step's
// place and why it waits; the leases that hold room, with what their owner
// is asked; and the latest released.
func (b *board) leases(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Leases == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no leases.")
		return
	}
	live, err := b.liveURL(r.Context(), c, url.Values{"view": {liveLeases}})
	if err != nil {
		b.internal(w, r, "leases not followed", err)
		return
	}
	who, _ := role.FromContext(r.Context())
	out, err := b.listLeases(r.Context(), c, formToken(r), mayAnswerFor(who))
	if err != nil {
		b.internal(w, r, "leases not read", err)
		return
	}
	b.render(w, r, http.StatusOK, "leases", view{Title: "Leases", Customer: c, Page: out, Live: live})
}

// listLeases returns customer c's leases as the page shows them.
func (b *board) listLeases(ctx context.Context, c eventlog.CustomerID, token string,
	may func(lease.Lease) bool) (leasesPage, error) {
	out := leasesPage{Customer: c, Token: token}
	err := b.Leases.Read(ctx, c, func(v *lease.View) {
		for i, l := range v.Queue() {
			row := leaseRowOf(l)
			row.Place = i + 1
			out.Queue = append(out.Queue, row)
		}
		var released []lease.Lease
		for _, l := range v.Leases() {
			switch {
			case l.State.HoldsRoom():
				row := leaseRowOf(l)
				row.MayAnswer = may(l)
				out.Holding = append(out.Holding, row)
			case l.State == lease.Released:
				released = append(released, l)
			}
		}
		slices.SortStableFunc(released, func(x, y lease.Lease) int {
			return cmp.Or(y.MovedAt.Compare(x.MovedAt), cmp.Compare(x.ID, y.ID))
		})
		if len(released) > releasedShown {
			out.Older, released = len(released)-releasedShown, released[:releasedShown]
		}
		out.Older += v.Forgotten()
		for _, l := range released {
			out.Released = append(out.Released, leaseRowOf(l))
		}
		for _, s := range v.ChangeSizes() {
			out.Changes = append(out.Changes, changeRow{Kind: s.Kind, Releases: s.Releases, Commits: s.Commits,
				Mean: fmt.Sprintf("%.1f", s.Mean), Median: fmt.Sprintf("%.1f", s.Median)})
		}
	})
	return out, err
}

func leaseRowOf(l lease.Lease) leaseRow {
	row := leaseRow{
		ID: l.ID, Agent: l.Agent, Owner: l.Owner, Kind: l.Step.Kind, Urgency: cmp.Or(l.Step.Urgency, lease.UrgencyNormal),
		Repo: l.Step.Repo, Command: l.Step.Command, State: string(l.State), Why: l.Reason,
		Holds: cmp.Or(l.Machine, l.Account), Asked: l.Asked,
		Requested: stampOf(l.RequestedAt), Moved: stampOf(l.MovedAt),
	}
	if l.Asked != "" {
		row.Asks = stampOf(l.AskedAt)
	}
	if c := l.Change; c != nil {
		row.Change = changeText(*c)
		if l.OverUsual > 0 {
			row.Review = fmt.Sprintf("Far larger than usual: 95%% of its kind stay within %d lines. A person should review it.", l.OverUsual)
		}
	}
	return row
}

// changeText says a claimed change's counts, each unknown one as such.
func changeText(c lease.Change) string {
	n := func(p *uint64) string {
		if p == nil {
			return "?"
		}
		return fmt.Sprint(*p)
	}
	return fmt.Sprintf("%s commits, +%s −%s lines, %s files", n(c.Commits), n(c.LinesAdded), n(c.LinesRemoved), n(c.Files))
}

// formToken returns the form token of the request's sign-in session, or
// "" with none.
func formToken(r *http.Request) string {
	if s, ok := oidc.SessionFrom(r.Context()); ok {
		return s.FormToken
	}
	return ""
}
