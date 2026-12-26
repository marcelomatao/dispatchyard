package grpctransport

import (
	"context"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// CreateCustomer creates a customer, as the calling admin.
func (a *adminService) CreateCustomer(ctx context.Context, req *adminv1.CreateCustomerRequest) (*adminv1.Customer, error) {
	if a.backend.Customers == nil {
		return nil, errUnavailable
	}
	id, _ := role.FromContext(ctx)
	c, err := a.backend.Customers.Create(ctx, id, eventlog.CustomerID(req.GetCustomerId()))
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return customerMsg(c), nil
}

// ListCustomers lists a page of the customers that the caller may read.
func (a *adminService) ListCustomers(ctx context.Context, req *adminv1.ListCustomersRequest) (*adminv1.ListCustomersResponse, error) {
	if a.backend.Customers == nil {
		return nil, errUnavailable
	}
	all, err := a.backend.Customers.List(ctx)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	id, _ := role.FromContext(ctx)
	all = slices.DeleteFunc(all, func(c customer.Customer) bool { return !role.Allows(id.For(string(c.ID)), role.Read) })
	cs, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListCustomersResponse{NextPageToken: next}
	for _, c := range cs {
		out.Customers = append(out.Customers, customerMsg(c))
	}
	return out, nil
}

func customerMsg(c customer.Customer) *adminv1.Customer {
	return &adminv1.Customer{
		Id: string(c.ID), CreateTime: timestamp(c.CreatedAt), CreatedBy: c.CreatedBy, Configured: c.Configured,
	}
}

// timestamp returns t as a protobuf timestamp, or nil for the zero time.
func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
