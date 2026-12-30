package grpctransport

import (
	"cmp"
	"context"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ListBlockers lists a page of a customer's blockers, by their clear
// fields, the soonest deadline first.
func (a *adminService) ListBlockers(ctx context.Context, req *adminv1.ListBlockersRequest) (*adminv1.ListBlockersResponse, error) {
	keep, err := blockerFilter(req)
	if err != nil {
		return nil, err
	}
	c, err := a.blockersOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	all, err := a.backend.Blockers.Blockers(ctx, c)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	now := a.now()
	all = slices.DeleteFunc(all, func(s blocker.Status) bool { return !keep(s, stateOf(s, now)) })
	slices.SortStableFunc(all, func(x, y blocker.Status) int {
		return cmp.Or(compareDeadlines(x.Deadline, y.Deadline), cmp.Compare(x.Seq, y.Seq))
	})
	bs, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListBlockersResponse{NextPageToken: next}
	for _, s := range bs {
		out.Blockers = append(out.Blockers, statusMsg(s, now))
	}
	return out, nil
}

// GetBlocker returns one blocker, opened, with its answer when it has one.
func (a *adminService) GetBlocker(ctx context.Context, req *adminv1.GetBlockerRequest) (*adminv1.Blocker, error) {
	c, err := a.blockersOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	b, s, err := a.backend.Blockers.Blocker(ctx, c, req.GetBlockerId())
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	out := statusMsg(s, a.now())
	out.Question, out.Options, out.HoldsUp, out.Kind, out.Repo = b.Question, b.Options, b.HoldsUp, b.Kind, b.Repo
	for _, e := range b.Evidence {
		out.Evidence = append(out.Evidence, &adminv1.Evidence{SeenTime: timestamp(e.SeenAt), Text: e.Text, Source: e.Source})
	}
	if s.AnswerSeq != 0 {
		rec, err := a.backend.Blockers.Recorded(ctx, c, s.ID)
		if err != nil {
			return nil, statusOf(ctx, a.log, err)
		}
		out.Answer = answerMsg(rec)
	}
	return out, nil
}

// blockersOf returns the customer named id, once it is known and the
// broker answers blockers.
func (a *adminService) blockersOf(ctx context.Context, id string) (eventlog.CustomerID, error) {
	c, err := a.customerOf(ctx, id)
	if err != nil {
		return "", err
	}
	if a.backend.Blockers == nil {
		return "", errUnavailable
	}
	return c, nil
}

// blockerFilter returns whether a blocker in a state passes the request's
// filters, or InvalidArgument for a level or state the API does not have.
func blockerFilter(req *adminv1.ListBlockersRequest) (func(blocker.Status, adminv1.BlockerState) bool, error) {
	var levels []blocker.Level
	for _, l := range req.GetLevels() {
		if l < adminv1.Level_LEVEL_A || l > adminv1.Level_LEVEL_D {
			return nil, status.Errorf(codes.InvalidArgument, "no such level: %d", l)
		}
		levels = append(levels, blocker.Level(l))
	}
	for _, s := range req.GetStates() {
		if s < adminv1.BlockerState_BLOCKER_STATE_OPEN || s > adminv1.BlockerState_BLOCKER_STATE_PAST_DEADLINE {
			return nil, status.Errorf(codes.InvalidArgument, "no such state: %d", s)
		}
	}
	before := req.GetDeadlineBefore()
	return func(s blocker.Status, st adminv1.BlockerState) bool {
		return (len(levels) == 0 || slices.Contains(levels, s.Level)) &&
			(len(req.GetStates()) == 0 || slices.Contains(req.GetStates(), st)) &&
			(before == nil || !s.Deadline.IsZero() && s.Deadline.Before(before.AsTime()))
	}, nil
}

// stateOf is where s stands at now: a blocker whose deadline has come can
// no longer be answered.
func stateOf(s blocker.Status, now time.Time) adminv1.BlockerState {
	switch {
	case s.AnswerSeq != 0:
		return adminv1.BlockerState_BLOCKER_STATE_ANSWERED
	case !s.Deadline.IsZero() && !now.Before(s.Deadline):
		return adminv1.BlockerState_BLOCKER_STATE_PAST_DEADLINE
	}
	return adminv1.BlockerState_BLOCKER_STATE_OPEN
}

// compareDeadlines orders deadlines soonest first, none last.
func compareDeadlines(x, y time.Time) int {
	switch {
	case x.IsZero() == y.IsZero():
		return x.Compare(y)
	case x.IsZero():
		return 1
	}
	return -1
}

func statusMsg(s blocker.Status, now time.Time) *adminv1.Blocker {
	return &adminv1.Blocker{
		Id: s.ID, Agent: s.Agent, SessionId: s.SessionID, Level: adminv1.Level(s.Level), State: stateOf(s, now),
		RaiseTime: timestamp(s.RaisedAt), DeadlineTime: timestamp(s.Deadline),
	}
}

func answerMsg(r answer.Recorded) *adminv1.Answer {
	a := r.Answer
	return &adminv1.Answer{
		BlockerId: a.BlockerID, Level: adminv1.Level(a.Level), Option: a.Option, Text: a.Text, Reason: r.Reason,
		AnsweredBy: a.By.Name, AnswererKind: a.By.Kind.String(), SignInMethod: a.SignIn.Method.String(),
		SignInTime: timestamp(a.SignIn.At), AnswerTime: timestamp(a.AnsweredAt), ExpireTime: timestamp(a.ExpiresAt),
		KeyId: a.KeyID, Signature: a.Wire().Signature,
	}
}

// now is the time the calls decide at.
func (a *adminService) now() time.Time {
	if a.backend.Clock != nil {
		return a.backend.Clock()
	}
	return time.Now()
}
