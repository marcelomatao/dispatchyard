package grpctransport

import (
	"encoding/json"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func TestLearnedValues(t *testing.T) {
	w := newWorld(t)
	values := learned.NewService(memory.New(), w.clock.Now)
	of := []string{"acme/shop", "render"}
	for i, data := range []string{`{"memory_bytes":1073741824}`, `{"memory_bytes":2147483648}`} {
		if _, err := values.Put(t.Context(), "local", lease.SizesLoop, []learned.New{{Of: of, Data: json.RawMessage(data), After: i, Runs: 20 + i, Why: "its runs"}}); err != nil {
			t.Fatal(err)
		}
	}
	client := startAdmin(t, anAdmin, w.backend)
	req := &adminv1.ListLearnedValuesRequest{CustomerId: "local"}
	if _, err := client.ListLearnedValues(t.Context(), req); status.Code(err) != codes.Unavailable {
		t.Errorf("ListLearnedValues with nothing learned from = %v, want Unavailable", err)
	}
	w.backend.Learned, w.backend.LearnedUsed = values, func(loop string, of []string) bool { return loop == lease.SizesLoop && of[1] == "render" }
	client = startAdmin(t, anAdmin, w.backend)
	l, err := client.ListLearnedValues(t.Context(), req)
	if err != nil || len(l.GetValues()) != 1 {
		t.Fatalf("ListLearnedValues = %v, %v", l, err)
	}
	v := l.GetValues()[0]
	if v.GetLoop() != lease.SizesLoop || len(v.GetOf()) != 2 || !v.GetUsed() || v.GetNow().GetVersion() != 2 || v.GetNow().GetRuns() != 21 ||
		v.GetNow().GetValue() == "" || v.GetNow().GetWhy() != "its runs" || !v.GetNow().GetLearnTime().AsTime().Equal(callNow) ||
		v.GetBefore().GetVersion() != 1 || v.GetBefore().GetValue() == v.GetNow().GetValue() || v.GetRolledBackBy() != "" {
		t.Errorf("a learned value = %v", v)
	}

	back := &adminv1.RollBackLearnedValueRequest{CustomerId: "local", Loop: v.GetLoop(), Of: v.GetOf(), Version: 2}
	if _, err := startAdmin(t, anOperator, w.backend).RollBackLearnedValue(t.Context(), back); status.Code(err) != codes.PermissionDenied {
		t.Errorf("RollBackLearnedValue as an operator = %v, want PermissionDenied", err)
	}
	for _, version := range []int32{2, 1} {
		back.Version = version
		if _, err := client.RollBackLearnedValue(t.Context(), back); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.RollBackLearnedValue(t.Context(), back); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("RollBackLearnedValue of none = %v, want FailedPrecondition", err)
	}
	l, err = client.ListLearnedValues(t.Context(), req)
	if v := l.GetValues()[0]; err != nil || v.GetNow() != nil || v.GetBefore() != nil || v.GetRolledBackBy() != anAdmin.Name || !v.GetRollBackTime().AsTime().Equal(callNow) {
		t.Errorf("a value rolled back = %v, %v", v, err)
	}
}
