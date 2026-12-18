package grpctransport

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var (
	callNow    = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	anAdmin    = role.NewIdentity("root@example.test", 0, role.Admin)
	anOperator = role.NewIdentity("ana@example.test", role.LevelD, role.Operator)
)

// startAdmin serves the admin API on backend to callers named as id.
func startAdmin(t *testing.T, id role.Identity, backend Backend) adminv1.AdminServiceClient {
	t.Helper()
	srv, err := New(Options{Version: "dev", Authenticator: as(id), Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	return startBufconn(t, srv)
}

func newCustomers(t *testing.T, store eventlog.Store) *customer.Service {
	t.Helper()
	s, err := customer.NewService(store, customer.Options{
		Clock: func() time.Time { return callNow }, Configured: []eventlog.CustomerID{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCustomers(t *testing.T) {
	client := startAdmin(t, anAdmin, Backend{Customers: newCustomers(t, memory.New())})
	got, err := client.CreateCustomer(t.Context(), &adminv1.CreateCustomerRequest{CustomerId: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetId() != "acme" || got.GetCreatedBy() != "root@example.test" ||
		!got.GetCreateTime().AsTime().Equal(callNow) || got.GetConfigured() {
		t.Errorf("CreateCustomer = %v", got)
	}
	if _, err := client.CreateCustomer(t.Context(), &adminv1.CreateCustomerRequest{CustomerId: "globex"}); err != nil {
		t.Fatal(err)
	}

	first, err := client.ListCustomers(t.Context(), &adminv1.ListCustomersRequest{PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if ids := customerIDs(first.GetCustomers()); len(ids) != 2 || ids[0] != "local" || ids[1] != "acme" ||
		first.GetNextPageToken() == "" {
		t.Fatalf("the first page = %v, next %q", ids, first.GetNextPageToken())
	}
	if !first.GetCustomers()[0].GetConfigured() || first.GetCustomers()[0].GetCreateTime() != nil {
		t.Errorf("the configured customer = %v", first.GetCustomers()[0])
	}
	rest, err := client.ListCustomers(t.Context(), &adminv1.ListCustomersRequest{
		PageSize: 2, PageToken: first.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ids := customerIDs(rest.GetCustomers()); len(ids) != 1 || ids[0] != "globex" || rest.GetNextPageToken() != "" {
		t.Errorf("the last page = %v, next %q", ids, rest.GetNextPageToken())
	}

	for _, tc := range []struct {
		id   string
		want codes.Code
	}{{"acme", codes.AlreadyExists}, {"local", codes.AlreadyExists}, {"Not An Id", codes.InvalidArgument}} {
		_, err := client.CreateCustomer(t.Context(), &adminv1.CreateCustomerRequest{CustomerId: tc.id})
		if status.Code(err) != tc.want {
			t.Errorf("CreateCustomer(%q) = %v, want %v", tc.id, err, tc.want)
		}
	}
}

func TestCustomersUnavailableWithoutALog(t *testing.T) {
	client := startAdmin(t, anAdmin, Backend{})
	if _, err := client.ListCustomers(t.Context(), &adminv1.ListCustomersRequest{}); status.Code(err) != codes.Unavailable {
		t.Errorf("ListCustomers = %v, want Unavailable", err)
	}
	_, err := client.CreateCustomer(t.Context(), &adminv1.CreateCustomerRequest{CustomerId: "acme"})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("CreateCustomer = %v, want Unavailable", err)
	}
}

func customerIDs(cs []*adminv1.Customer) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.GetId())
	}
	return out
}

func TestCustomersAreForAdminsOnly(t *testing.T) {
	client := startAdmin(t, anOperator, Backend{Customers: newCustomers(t, memory.New())})
	_, err := client.CreateCustomer(t.Context(), &adminv1.CreateCustomerRequest{CustomerId: "acme"})
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("CreateCustomer as an operator = %v, want PermissionDenied", err)
	}
}
