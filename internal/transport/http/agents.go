package httptransport

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
)

// sessionsShown is how many sessions the agents page shows, the most
// recently seen first.
const sessionsShown = 100

// sessionRow is one agent session as the page shows it.
type sessionRow struct {
	ID, Agent, Label, Doing string
	Stale                   bool
	Registered, LastSeen    *stamp
}

// agentsPage is a customer's agents and their sessions.
type agentsPage struct {
	Agents   []agentsession.AgentSummary
	Sessions []sessionRow
	// Older is how many sessions, seen longer ago, are not shown.
	Older int
}

// agents lists a customer's agents, with how many of their sessions are
// live and stale, and their sessions, the most recently seen first, each
// with what it last said it was doing.
func (b *board) agents(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Sessions == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no agent sessions.")
		return
	}
	var out agentsPage
	var sessions []agentsession.Session
	err := b.Sessions.Read(r.Context(), c, func(v *agentsession.View) {
		out.Agents, sessions = v.Agents(), v.Sessions()
	})
	if err != nil {
		b.internal(w, r, "agent sessions not read", err)
		return
	}
	slices.SortStableFunc(sessions, func(x, y agentsession.Session) int {
		return cmp.Or(y.LastSeen.Compare(x.LastSeen), cmp.Compare(x.ID, y.ID))
	})
	if len(sessions) > sessionsShown {
		out.Older, sessions = len(sessions)-sessionsShown, sessions[:sessionsShown]
	}
	for _, s := range sessions {
		out.Sessions = append(out.Sessions, sessionRow{
			ID: s.ID, Agent: s.Agent, Label: s.Label, Doing: s.Doing, Stale: s.Stale,
			Registered: stampOf(s.RegisteredAt), LastSeen: stampOf(s.LastSeen),
		})
	}
	b.render(w, r, http.StatusOK, "agents", view{Title: "Agents", Customer: c, Page: out})
}
