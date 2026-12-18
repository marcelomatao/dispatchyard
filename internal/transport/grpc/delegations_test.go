package grpctransport

import (
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// delegationsBackend is a backend with customer "local", whose registered
// agents are lead-bot and build-bot.
func delegationsBackend(t *testing.T, clock *testClock) Backend {
	t.Helper()
	store := memory.New()
	registered := func(c eventlog.CustomerID, name string) bool {
		return c == "local" && (name == "lead-bot" || name == "build-bot")
	}
	return Backend{
		Customers:   newCustomers(t, store),
		Delegations: delegation.NewService(store, delegation.Options{Clock: clock.Now, Registered: registered}),
		Clock:       clock.Now,
	}
}

func delegationReq() *adminv1.CreateDelegationRequest {
	return &adminv1.CreateDelegationRequest{
		CustomerId: "local", Agent: "lead-bot", MaxLevel: adminv1.Level_LEVEL_C, Agents: []string{"build-bot"},
		ExpireTime: timestamppb.New(callNow.Add(24 * time.Hour)),
	}
}

func TestDelegations(t *testing.T) {
	clock := &testClock{now: callNow}
	client := startAdmin(t, anAdmin, delegationsBackend(t, clock))

	d, err := client.CreateDelegation(t.Context(), delegationReq())
	if err != nil {
		t.Fatal(err)
	}
	if d.GetId() == "" || d.GetAgent() != "lead-bot" || d.GetMaxLevel() != adminv1.Level_LEVEL_C ||
		!slices.Equal(d.GetAgents(), []string{"build-bot"}) || d.GetGrantedBy() != anAdmin.Name ||
		!d.GetGrantTime().AsTime().Equal(callNow) || !d.GetExpireTime().AsTime().Equal(callNow.Add(24*time.Hour)) ||
		d.GetRevokeTime() != nil || !d.GetInForce() {
		t.Errorf("CreateDelegation = %v", d)
	}

	clock.Advance(time.Minute)
	revoked, err := client.RevokeDelegation(t.Context(), &adminv1.RevokeDelegationRequest{CustomerId: "local", DelegationId: d.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if revoked.GetInForce() || !revoked.GetRevokeTime().AsTime().Equal(callNow.Add(time.Minute)) ||
		revoked.GetRevokedBy() != anAdmin.Name {
		t.Errorf("RevokeDelegation = %v", revoked)
	}

	second, err := client.CreateDelegation(t.Context(), delegationReq())
	if err != nil {
		t.Fatal(err)
	}
	list, err := client.ListDelegations(t.Context(), &adminv1.ListDelegationsRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if ds := list.GetDelegations(); len(ds) != 2 || ds[0].GetId() != d.GetId() || ds[0].GetInForce() ||
		ds[1].GetId() != second.GetId() || !ds[1].GetInForce() {
		t.Errorf("ListDelegations = %v", ds)
	}
	clock.Advance(24 * time.Hour)
	list, err = client.ListDelegations(t.Context(), &adminv1.ListDelegationsRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if ds := list.GetDelegations(); len(ds) != 2 || ds[1].GetInForce() {
		t.Errorf("a day later, ListDelegations = %v, want the second expired", ds)
	}
}

func TestDelegationsRefusals(t *testing.T) {
	clock := &testClock{now: callNow}
	backend := delegationsBackend(t, clock)
	client := startAdmin(t, anAdmin, backend)
	for _, tc := range []struct {
		name   string
		change func(*adminv1.CreateDelegationRequest)
		want   codes.Code
	}{
		{"an agent not registered", func(r *adminv1.CreateDelegationRequest) { r.Agent = "stray-bot" }, codes.InvalidArgument},
		{"level D", func(r *adminv1.CreateDelegationRequest) { r.MaxLevel = adminv1.Level_LEVEL_D }, codes.InvalidArgument},
		{"no level", func(r *adminv1.CreateDelegationRequest) { r.MaxLevel = 0 }, codes.InvalidArgument},
		{"no expiry", func(r *adminv1.CreateDelegationRequest) { r.ExpireTime = nil }, codes.InvalidArgument},
		{"an unknown customer", func(r *adminv1.CreateDelegationRequest) { r.CustomerId = "globex" }, codes.NotFound},
	} {
		req := delegationReq()
		tc.change(req)
		if _, err := client.CreateDelegation(t.Context(), req); status.Code(err) != tc.want {
			t.Errorf("%s: CreateDelegation = %v, want %v", tc.name, err, tc.want)
		}
	}
	_, err := client.RevokeDelegation(t.Context(), &adminv1.RevokeDelegationRequest{CustomerId: "local", DelegationId: "dlg_nope"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("RevokeDelegation(unknown) = %v, want NotFound", err)
	}
	operator := startAdmin(t, anOperator, backend)
	if _, err := operator.CreateDelegation(t.Context(), delegationReq()); status.Code(err) != codes.PermissionDenied {
		t.Errorf("CreateDelegation as an operator = %v, want PermissionDenied", err)
	}
	if _, err := operator.ListDelegations(t.Context(), &adminv1.ListDelegationsRequest{CustomerId: "local"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("ListDelegations as an operator = %v, want PermissionDenied", err)
	}
}
