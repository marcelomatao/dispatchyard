package contract

import (
	"encoding/json"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
)

// ModelAccount checks the model-account protocol's promises against a plugin
// whose account named account may call model for any customer:
//   - the account is listed, with that model;
//   - a call returns the whole answer, JSON of the schema asked for, with
//     what it used;
//   - an account the plugin does not have is NotFound, and a model the
//     account may not call PermissionDenied;
//   - a call with no input, no schema or no limit is InvalidArgument.
func ModelAccount(t *testing.T, conn grpc.ClientConnInterface, account, model string) {
	t.Helper()
	describes(t, conn, "model_account")
	m := modelaccountv1.NewModelAccountClient(conn)
	call := func(change func(*modelaccountv1.CompleteRequest)) (*modelaccountv1.CompleteResponse, error) {
		r := &modelaccountv1.CompleteRequest{
			Customer: "contract", Account: account, Model: model, Effort: "low", MaxOutputTokens: 1000,
			Instructions: "Answer with ok set to true.", Input: "Are you there?",
			Schema: `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`,
		}
		if change != nil {
			change(r)
		}
		return m.Complete(ctx(t), r)
	}
	out, err := call(nil)
	var got struct {
		OK *bool `json:"ok"`
	}
	if err != nil || out.GetOutcome() != modelaccountv1.CompleteResponse_OUTCOME_DONE ||
		json.Unmarshal([]byte(out.GetText()), &got) != nil || got.OK == nil {
		t.Fatalf("Complete = %v, %v; want done, with JSON of the schema", out, err)
	}
	if out.GetModel() == "" || out.GetInputTokens() == 0 || out.GetOutputTokens() == 0 || out.GetCachedInputTokens() > out.GetInputTokens() {
		t.Errorf("Complete = %v; want the model and what the call used", out)
	}
	_, err = call(func(r *modelaccountv1.CompleteRequest) { r.Account = "no-such-account" })
	refused(t, "a call with an account it does not have", err, codes.NotFound)
	_, err = call(func(r *modelaccountv1.CompleteRequest) { r.Model = "no-such-model" })
	refused(t, "a call to a model the account may not call", err, codes.PermissionDenied)
	for name, change := range map[string]func(*modelaccountv1.CompleteRequest){
		"no input":             func(r *modelaccountv1.CompleteRequest) { r.Input = "" },
		"no schema":            func(r *modelaccountv1.CompleteRequest) { r.Schema = "" },
		"no limit on its size": func(r *modelaccountv1.CompleteRequest) { r.MaxOutputTokens = 0 },
	} {
		_, err = call(change)
		refused(t, "a call with "+name, err, codes.InvalidArgument)
	}
	list, err := m.ListAccounts(ctx(t), &modelaccountv1.ListAccountsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range list.GetAccounts() {
		for _, name := range a.GetModels() {
			found = found || a.GetCustomer() == "" && a.GetName() == account && name == model && a.GetProvider() != ""
		}
		for _, q := range a.GetQuotas() {
			if q.GetName() == "" || q.GetLimit() == 0 || !q.GetResetsAt().IsValid() {
				t.Errorf("account %s has the quota %v; want a name, a limit and a reset", a.GetName(), q)
			}
		}
	}
	if !found {
		t.Errorf("ListAccounts = %v; want account %s with model %s", list, account, model)
	}
}
