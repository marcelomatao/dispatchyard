package grpctransport

import (
	"context"

	"google.golang.org/protobuf/types/known/durationpb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
)

// ListAgents lists a page of a customer's agents.
func (a *adminService) ListAgents(ctx context.Context, req *adminv1.ListAgentsRequest) (*adminv1.ListAgentsResponse, error) {
	var all []agentsession.AgentSummary
	if err := a.readSessions(ctx, req.GetCustomerId(), func(v *agentsession.View) { all = v.Agents() }); err != nil {
		return nil, err
	}
	agents, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListAgentsResponse{NextPageToken: next}
	for _, g := range agents {
		out.Agents = append(out.Agents, &adminv1.Agent{
			Name: g.Name, Owner: g.Owner, LiveSessions: int32(g.Live), StaleSessions: int32(g.Stale), //nolint:gosec // counts of sessions in one log
		})
	}
	return out, nil
}

// ListSessions lists a page of a customer's agent sessions, of one agent
// when the request names it.
func (a *adminService) ListSessions(ctx context.Context, req *adminv1.ListSessionsRequest) (*adminv1.ListSessionsResponse, error) {
	var all []agentsession.Session
	err := a.readSessions(ctx, req.GetCustomerId(), func(v *agentsession.View) {
		for _, s := range v.Sessions() {
			if req.GetAgent() == "" || s.Agent == req.GetAgent() {
				all = append(all, s)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	sessions, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListSessionsResponse{NextPageToken: next}
	for _, s := range sessions {
		out.Sessions = append(out.Sessions, &adminv1.Session{
			Id: s.ID, Agent: s.Agent, Owner: s.Owner, Label: s.Label, Doing: s.Doing,
			HeartbeatInterval: durationpb.New(s.HeartbeatEvery), RegisterTime: timestamp(s.RegisteredAt),
			LastSeenTime: timestamp(s.LastSeen), StaleTime: timestamp(s.StaleAt), Stale: s.Stale,
		})
	}
	return out, nil
}

// readSessions calls fn with the customer's sessions view.
func (a *adminService) readSessions(ctx context.Context, customer string, fn func(*agentsession.View)) error {
	c, err := a.customerOf(ctx, customer)
	if err != nil {
		return err
	}
	if a.backend.Sessions == nil {
		return errUnavailable
	}
	if err := a.backend.Sessions.Read(ctx, c, fn); err != nil {
		return statusOf(ctx, a.log, err)
	}
	return nil
}
