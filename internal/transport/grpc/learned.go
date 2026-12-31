package grpctransport

import (
	"context"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/learning"
)

// ListLearnedValues lists a page of what the broker learned from a
// customer's log.
func (a *adminService) ListLearnedValues(ctx context.Context, req *adminv1.ListLearnedValuesRequest) (*adminv1.ListLearnedValuesResponse, error) {
	c, err := a.learnedOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	var all []learned.Learned
	if err := a.backend.Learned.Read(ctx, c, func(v *learned.View) { all = v.All() }); err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	ls, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListLearnedValuesResponse{NextPageToken: next}
	for _, l := range ls {
		m := &adminv1.LearnedValue{Loop: l.Loop, Of: l.Of, RolledBackBy: l.RolledBackBy, RollBackTime: timestamp(l.RolledBackAt),
			Used: a.backend.LearnedUsed != nil && a.backend.LearnedUsed(l.Loop, l.Of)}
		if n := len(l.Values); n > 0 {
			m.Now = learnedMsg(l.Loop, l.Values[n-1])
			if n > 1 {
				m.Before = learnedMsg(l.Loop, l.Values[n-2])
			}
		}
		out.Values = append(out.Values, m)
	}
	return out, nil
}

// RollBackLearnedValue takes the version in force that the request names out
// of force, as the calling admin.
func (a *adminService) RollBackLearnedValue(ctx context.Context, req *adminv1.RollBackLearnedValueRequest) (*adminv1.RollBackLearnedValueResponse, error) {
	c, err := a.learnedOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	id, _ := role.FromContext(ctx)
	if err := a.backend.Learned.RollBack(ctx, id, c, req.GetLoop(), req.GetOf(), int(req.GetVersion())); err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return &adminv1.RollBackLearnedValueResponse{}, nil
}

// learnedOf returns the customer named id, once it is known and the broker
// learns.
func (a *adminService) learnedOf(ctx context.Context, id string) (eventlog.CustomerID, error) {
	c, err := a.customerOf(ctx, id)
	if err != nil {
		return "", err
	}
	if a.backend.Learned == nil {
		return "", errUnavailable
	}
	return c, nil
}

func learnedMsg(loop string, v learned.Value) *adminv1.LearnedVersion {
	return &adminv1.LearnedVersion{Version: int32(v.Version), Value: learning.Describe(loop, v), Runs: int32(v.Runs), Why: v.Why, //nolint:gosec // both are counted one by one
		LearnTime: timestamp(v.At)}
}
