package grpctransport

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// DefaultFreshSignIn is how recent a person's sign-in must be to answer a
// blocker of level C or D when Backend.FreshSignIn is zero.
const DefaultFreshSignIn = answer.DefaultFreshSignIn

// Paging of the list calls.
const (
	defaultPageSize = 100
	maxPageSize     = 1000
	// maxPageBytes keeps a page of long items under the 4 MiB that a gRPC
	// client takes.
	maxPageBytes = 3 << 20
)

// Backend is what the admin calls read and change: the domain's services,
// which package server builds. A call whose service is nil answers
// Unavailable, as on a broker that keeps no log.
type Backend struct {
	// Customers are the broker's customers. Every call about one customer
	// answers NotFound for a customer it does not know.
	Customers Customers
	// Sessions are the agents' sessions.
	Sessions Sessions
	// Blockers reads blockers and records people's answers.
	Blockers Blockers
	// Delegations are admins' delegations to manager agents.
	Delegations Delegations
	// Rules are the customers' rules.
	Rules Rules
	// Learned are the values learned from the customers' logs, and
	// LearnedUsed says whether the broker uses what a loop learned of a
	// thing. Nil means it uses none.
	Learned     Learned
	LearnedUsed func(loop string, of []string) bool
	// FreshSignIn is how recent a person's sign-in must be to answer a
	// blocker of level C or D; zero means DefaultFreshSignIn.
	FreshSignIn time.Duration
	// Clock is the time the calls decide at. Nil means time.Now.
	Clock func() time.Time
}

// Customers is what the admin calls use of *customer.Service.
type Customers interface {
	Create(ctx context.Context, admin role.Identity, id eventlog.CustomerID) (customer.Customer, error)
	List(ctx context.Context) ([]customer.Customer, error)
	Exists(ctx context.Context, id eventlog.CustomerID) (bool, error)
}

// Sessions is what the admin calls use of *agentsession.Service.
type Sessions interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*agentsession.View)) error
}

// Blockers is what the admin calls use of *answer.Service.
type Blockers interface {
	Blockers(ctx context.Context, c eventlog.CustomerID) ([]blocker.Status, error)
	Blocker(ctx context.Context, c eventlog.CustomerID, id string) (blocker.Blocker, blocker.Status, error)
	Recorded(ctx context.Context, c eventlog.CustomerID, id string) (answer.Recorded, error)
	Answer(ctx context.Context, g answer.Given) (answer.Answer, error)
	Reverse(ctx context.Context, g answer.Given, seq uint64) (answer.Answer, error)
}

// Delegations is what the admin calls use of *delegation.Service.
type Delegations interface {
	Delegate(ctx context.Context, admin role.Identity, req delegation.Request) (delegation.Delegation, error)
	Revoke(ctx context.Context, admin role.Identity, c eventlog.CustomerID, id string) (delegation.Delegation, error)
	List(ctx context.Context, c eventlog.CustomerID) ([]delegation.Delegation, error)
}

// Rules is what the admin calls use of *rules.Service.
type Rules interface {
	List(ctx context.Context, c eventlog.CustomerID) ([]rules.Stored, error)
	Propose(ctx context.Context, by role.Identity, c eventlog.CustomerID, rs []rules.Rule) (int, error)
	Confirm(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Reject(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Rollback(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
	Remove(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error
}

// Learned is what the admin calls use of *learned.Service.
type Learned interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*learned.View)) error
	RollBack(ctx context.Context, by role.Identity, c eventlog.CustomerID, loop string, of []string, n int) error
}

var (
	_ Customers   = (*customer.Service)(nil)
	_ Sessions    = (*agentsession.Service)(nil)
	_ Blockers    = (*answer.Service)(nil)
	_ Delegations = (*delegation.Service)(nil)
	_ Rules       = (*rules.Service)(nil)
	_ Learned     = (*learned.Service)(nil)
)

var (
	errUnavailable = status.Error(codes.Unavailable, "not available: this broker keeps no event log")
	errNoCustomer  = status.Error(codes.NotFound, "no such customer")
)

// codeOf gives the domain's errors the codes callers see; their messages
// name a field and a rule, never what an agent or a person wrote.
var codeOf = []struct {
	err  error
	code codes.Code
}{
	{answer.ErrSignInNeeded, codes.Unauthenticated},
	{customer.ErrForbidden, codes.PermissionDenied},
	{delegation.ErrForbidden, codes.PermissionDenied},
	{answer.ErrNotAllowed, codes.PermissionDenied},
	{rules.ErrForbidden, codes.PermissionDenied},
	{learned.ErrForbidden, codes.PermissionDenied},
	{customer.ErrInvalid, codes.InvalidArgument},
	{delegation.ErrInvalid, codes.InvalidArgument},
	{answer.ErrInvalid, codes.InvalidArgument},
	{rules.ErrInvalid, codes.InvalidArgument},
	{customer.ErrExists, codes.AlreadyExists},
	{answer.ErrNoBlocker, codes.NotFound},
	{delegation.ErrNotFound, codes.NotFound},
	{rules.ErrNotFound, codes.NotFound},
	{rules.ErrNotWaiting, codes.FailedPrecondition},
	{rules.ErrNotInForce, codes.FailedPrecondition},
	{rules.ErrNotBefore, codes.FailedPrecondition},
	{learned.ErrNotNow, codes.FailedPrecondition},
	{answer.ErrAnswered, codes.FailedPrecondition},
	{answer.ErrNotAnswered, codes.FailedPrecondition},
	{answer.ErrReplaced, codes.FailedPrecondition},
	{answer.ErrPastDeadline, codes.FailedPrecondition},
	{sealing.ErrKeyDestroyed, codes.FailedPrecondition},
	{answer.ErrNoSigner, codes.Unavailable},
}

// statusOf returns err as the status error a caller sees. An error the
// domain does not name is logged with log, which may be nil, and answered
// Internal with no detail, since it may describe the server.
func statusOf(ctx context.Context, log *slog.Logger, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	for _, c := range codeOf {
		if errors.Is(err, c.err) {
			return status.Error(c.code, err.Error())
		}
	}
	if log != nil {
		log.ErrorContext(ctx, "admin call failed", "err", err)
	}
	return status.Error(codes.Internal, "internal error")
}

// page returns the page of items that token and size ask for, and the
// token of the next page, empty after the last. The token is the offset
// of the page's first item; a size of zero means defaultPageSize, and one
// over maxPageSize is cut to it.
func page[T any](items []T, size int32, token string) ([]T, string, error) {
	return pageWithin(items, size, token, nil)
}

// pageWithin is page for items that can be long: weigh, when given, says how
// many bytes an item takes, and the page ends before it has more than
// maxPageBytes, but for an item longer than that by itself.
func pageWithin[T any](items []T, size int32, token string, weigh func(T) int) ([]T, string, error) {
	n := int(size)
	switch {
	case n < 0:
		return nil, "", status.Error(codes.InvalidArgument, "page_size is negative")
	case n == 0:
		n = defaultPageSize
	case n > maxPageSize:
		n = maxPageSize
	}
	from := 0
	if token != "" {
		var err error
		if from, err = strconv.Atoi(token); err != nil || from < 0 || from > len(items) {
			return nil, "", status.Error(codes.InvalidArgument, "page_token is not one a list call gave")
		}
	}
	to := min(from+n, len(items))
	for i, sum := from, 0; i < to && weigh != nil; i++ {
		if sum += weigh(items[i]); sum > maxPageBytes && i > from {
			to = i
		}
	}
	next := ""
	if to < len(items) {
		next = strconv.Itoa(to)
	}
	return items[from:to], next, nil
}

// customerOf returns the customer a call names, once the broker knows it.
func (a *adminService) customerOf(ctx context.Context, id string) (eventlog.CustomerID, error) {
	if id == "" {
		return "", status.Error(codes.InvalidArgument, "customer is not set")
	}
	if a.backend.Customers == nil {
		return "", errUnavailable
	}
	c := eventlog.CustomerID(id)
	ok, err := a.backend.Customers.Exists(ctx, c)
	switch {
	case err != nil:
		return "", statusOf(ctx, a.log, err)
	case !ok:
		return "", errNoCustomer
	}
	return c, nil
}
