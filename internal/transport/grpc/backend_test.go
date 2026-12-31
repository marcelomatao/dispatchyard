package grpctransport

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// TestStatusOf is the table of the domain's errors and the codes callers
// see for them. An error it does not know is Internal, with no detail.
func TestStatusOf(t *testing.T) {
	tests := []struct {
		err  error
		want codes.Code
	}{
		{customer.ErrForbidden, codes.PermissionDenied},
		{delegation.ErrForbidden, codes.PermissionDenied},
		{answer.ErrNotAllowed, codes.PermissionDenied},
		{customer.ErrInvalid, codes.InvalidArgument},
		{delegation.ErrInvalid, codes.InvalidArgument},
		{answer.ErrInvalid, codes.InvalidArgument},
		{customer.ErrExists, codes.AlreadyExists},
		{answer.ErrNoBlocker, codes.NotFound},
		{delegation.ErrNotFound, codes.NotFound},
		{answer.ErrAnswered, codes.FailedPrecondition},
		{answer.ErrNotAnswered, codes.FailedPrecondition},
		{answer.ErrReplaced, codes.FailedPrecondition},
		{answer.ErrPastDeadline, codes.FailedPrecondition},
		{sealing.ErrKeyDestroyed, codes.FailedPrecondition},
		{answer.ErrNoSigner, codes.Unavailable},
		{errors.New("disk on fire at /var/lib/x"), codes.Internal},
	}
	for _, tc := range tests {
		t.Run(tc.err.Error(), func(t *testing.T) {
			got := status.Convert(statusOf(t.Context(), nil, fmt.Errorf("wrapped: %w", tc.err)))
			if got.Code() != tc.want {
				t.Errorf("code = %v, want %v", got.Code(), tc.want)
			}
			if tc.want == codes.Internal && got.Message() != "internal error" {
				t.Errorf("an internal error says %q to the caller", got.Message())
			}
		})
	}
	if statusOf(t.Context(), nil, nil) != nil {
		t.Error("statusOf(nil) is not nil")
	}
}

// A page of long items ends before it is longer than a client takes.
func TestPageWithin(t *testing.T) {
	size := func(n int) int { return n }
	items := []int{maxPageBytes / 2, maxPageBytes / 2, 1, maxPageBytes + 1, 1}
	var got [][]int
	token := ""
	for {
		p, next, err := pageWithin(items, 0, token, size)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
		if token = next; next == "" {
			break
		}
	}
	if want := [][]int{items[:2], items[2:3], items[3:4], items[4:]}; !reflect.DeepEqual(got, want) {
		t.Errorf("pages %v, want %v", got, want)
	}
}

func TestPage(t *testing.T) {
	items := make([]int, 250)
	for i := range items {
		items[i] = i
	}
	got, next, err := page(items, 0, "")
	if err != nil || len(got) != defaultPageSize || got[0] != 0 || next != strconv.Itoa(defaultPageSize) {
		t.Fatalf("the first page = %d items from %v, next %q, %v", len(got), got[:1], next, err)
	}
	got, next, err = page(items, 100, next)
	if err != nil || len(got) != 100 || got[0] != 100 || next != "200" {
		t.Fatalf("the second page = %d items, next %q, %v", len(got), next, err)
	}
	got, next, err = page(items, 100, next)
	if err != nil || !slices.Equal(got, items[200:]) || next != "" {
		t.Fatalf("the last page = %d items, next %q, %v", len(got), next, err)
	}
	many := make([]int, maxPageSize+10)
	if got, next, _ := page(many, maxPageSize+5, ""); len(got) != maxPageSize || next != strconv.Itoa(maxPageSize) {
		t.Errorf("a page over the most = %d items, next %q, want %d", len(got), next, maxPageSize)
	}
	for _, bad := range []string{"x", "-1", "251", "1e3"} {
		if _, _, err := page(items, 10, bad); status.Code(err) != codes.InvalidArgument {
			t.Errorf("page token %q = %v, want InvalidArgument", bad, err)
		}
	}
	if _, _, err := page(items, -1, ""); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a negative page size = %v, want InvalidArgument", err)
	}
}

func TestCustomerOf(t *testing.T) {
	customers, err := customer.NewService(memory.New(), customer.Options{Configured: []eventlog.CustomerID{"local"}})
	if err != nil {
		t.Fatal(err)
	}
	a := &adminService{backend: Backend{Customers: customers}}
	if c, err := a.customerOf(t.Context(), "local"); err != nil || c != "local" {
		t.Errorf("customerOf(local) = %q, %v", c, err)
	}
	for _, tc := range []struct {
		name, id string
		svc      *adminService
		want     codes.Code
	}{
		{"an unknown customer", "acme", a, codes.NotFound},
		{"the registry's log", string(customer.Registry), a, codes.NotFound},
		{"no customer", "", a, codes.InvalidArgument},
		{"a broker with no customers", "local", &adminService{}, codes.Unavailable},
	} {
		if _, err := tc.svc.customerOf(t.Context(), tc.id); status.Code(err) != tc.want {
			t.Errorf("%s: customerOf = %v, want %v", tc.name, err, tc.want)
		}
	}
}
