package httptransport

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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

// agents lists a customer's agents and their sessions (see listAgents).
func (b *board) agents(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Sessions == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no agent sessions.")
		return
	}
	live, err := b.liveURL(r.Context(), c, url.Values{"view": {liveAgents}})
	if err != nil {
		b.internal(w, r, "agent sessions not followed", err)
		return
	}
	out, err := b.listAgents(r.Context(), c)
	if err != nil {
		b.internal(w, r, "agent sessions not read", err)
		return
	}
	b.render(w, r, http.StatusOK, "agents", view{Title: "Agents", Customer: c, Page: out, Live: live})
}

// listAgents returns customer c's agents, with how many of their sessions
// are live and stale, and their sessions, the most recently seen first,
// each with what it last said it was doing.
func (b *board) listAgents(ctx context.Context, c eventlog.CustomerID) (agentsPage, error) {
	var out agentsPage
	var sessions []agentsession.Session
	forgotten := 0
	err := b.Sessions.Read(ctx, c, func(v *agentsession.View) {
		out.Agents, sessions, forgotten = v.Agents(), v.Sessions(), v.Forgotten()
	})
	if err != nil {
		return agentsPage{}, err
	}
	slices.SortStableFunc(sessions, func(x, y agentsession.Session) int {
		return cmp.Or(y.LastSeen.Compare(x.LastSeen), cmp.Compare(x.ID, y.ID))
	})
	if len(sessions) > sessionsShown {
		out.Older, sessions = len(sessions)-sessionsShown, sessions[:sessionsShown]
	}
	out.Older += forgotten
	for _, s := range sessions {
		out.Sessions = append(out.Sessions, sessionRow{
			ID: s.ID, Agent: s.Agent, Label: s.Label, Doing: s.Doing, Stale: s.Stale,
			Registered: stampOf(s.RegisteredAt), LastSeen: stampOf(s.LastSeen),
		})
	}
	return out, nil
}
