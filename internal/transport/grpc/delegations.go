package grpctransport

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// CreateDelegation records a delegation, granted by the calling admin.
func (a *adminService) CreateDelegation(ctx context.Context, req *adminv1.CreateDelegationRequest) (*adminv1.Delegation, error) {
	l := req.GetMaxLevel()
	if l < adminv1.Level_LEVEL_A || l > adminv1.Level_LEVEL_D {
		return nil, status.Error(codes.InvalidArgument, "max_level is not one of A, B, C, D")
	}
	if err := req.GetExpireTime().CheckValid(); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "expire_time: %v", err)
	}
	c, err := a.delegationsOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	id, _ := role.FromContext(ctx)
	d, err := a.backend.Delegations.Delegate(ctx, id, delegation.Request{
		Customer: c, Agent: req.GetAgent(), MaxLevel: blocker.Level(l),
		Scope: delegation.Scope{Agents: req.GetAgents()}, ExpiresAt: req.GetExpireTime().AsTime(),
	})
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return delegationMsg(d, a.now()), nil
}

// ListDelegations lists a page of a customer's delegations.
func (a *adminService) ListDelegations(ctx context.Context, req *adminv1.ListDelegationsRequest) (*adminv1.ListDelegationsResponse, error) {
	c, err := a.delegationsOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	all, err := a.backend.Delegations.List(ctx, c)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	ds, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	now := a.now()
	out := &adminv1.ListDelegationsResponse{NextPageToken: next}
	for _, d := range ds {
		out.Delegations = append(out.Delegations, delegationMsg(d, now))
	}
	return out, nil
}

// RevokeDelegation ends a delegation, as the calling admin.
func (a *adminService) RevokeDelegation(ctx context.Context, req *adminv1.RevokeDelegationRequest) (*adminv1.Delegation, error) {
	c, err := a.delegationsOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	id, _ := role.FromContext(ctx)
	d, err := a.backend.Delegations.Revoke(ctx, id, c, req.GetDelegationId())
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return delegationMsg(d, a.now()), nil
}

// delegationsOf returns the customer named id, once it is known and the
// broker keeps delegations.
func (a *adminService) delegationsOf(ctx context.Context, id string) (eventlog.CustomerID, error) {
	c, err := a.customerOf(ctx, id)
	if err != nil {
		return "", err
	}
	if a.backend.Delegations == nil {
		return "", errUnavailable
	}
	return c, nil
}

func delegationMsg(d delegation.Delegation, now time.Time) *adminv1.Delegation {
	return &adminv1.Delegation{
		Id: d.ID, Agent: d.Agent, MaxLevel: adminv1.Level(d.MaxLevel), Agents: d.Scope.Agents,
		GrantedBy: d.By, GrantTime: timestamp(d.GrantedAt), ExpireTime: timestamp(d.ExpiresAt),
		RevokeTime: timestamp(d.RevokedAt), RevokedBy: d.RevokedBy,
		InForce: d.RevokedAt.IsZero() && !now.Before(d.GrantedAt) && now.Before(d.ExpiresAt),
	}
}
