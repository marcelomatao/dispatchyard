package server

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// oneAccount is a model-account plugin with one account.
type oneAccount struct {
	modelaccountv1.ModelAccountClient
}

func (oneAccount) ListAccounts(context.Context, *modelaccountv1.ListAccountsRequest, ...grpc.CallOption) (*modelaccountv1.ListAccountsResponse, error) {
	return &modelaccountv1.ListAccountsResponse{Accounts: []*modelaccountv1.Account{{Name: "claude", Provider: "anthropic",
		Quotas: []*modelaccountv1.Quota{{Name: "requests", Limit: 50, Used: 1, ResetsAt: timestamppb.New(time.Now().Add(time.Minute))}}}}}, nil
}

// The leader records the accounts' quotas as soon as it sweeps, and stops
// with the sweeper.
func TestSweeperRecordsTheModelAccountsQuotas(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	a := AgentSessions{Store: memory.New(), Keys: testKeys(t), Ticks: make(chan time.Time), ModelAccounts: oneAccount{}}
	stop := a.startSweeper(t.Context(), []eventlog.CustomerID{acme}, nil)
	wait, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := a.Store.Wait(wait, acme, 0); err != nil {
		t.Fatalf("no event: %v", err)
	}
	stop()
	if err := resource.NewService(a.Store, nil).Read(t.Context(), acme, func(v *resource.View) {
		if got, ok := v.Account("claude"); !ok || got.Quotas[0].Used != 1 {
			t.Errorf("the log has %+v, %v", got, ok)
		}
	}); err != nil {
		t.Fatal(err)
	}
}
