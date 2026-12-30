package adminv1_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// routes is every admin call by the route admin_http.yaml gives it, as
// "VERB /path" with the path parameters named as the OpenAPI file names
// them (in JSON form), and its OpenAPI operation id.
var routes = map[string]string{
	"GET /v1/health":                                                    "AdminService_Health",
	"GET /v1/version":                                                   "AdminService_Version",
	"POST /v1/customers":                                                "AdminService_CreateCustomer",
	"GET /v1/customers":                                                 "AdminService_ListCustomers",
	"GET /v1/customers/{customerId}/agents":                             "AdminService_ListAgents",
	"GET /v1/customers/{customerId}/sessions":                           "AdminService_ListSessions",
	"GET /v1/customers/{customerId}/blockers":                           "AdminService_ListBlockers",
	"GET /v1/customers/{customerId}/blockers/{blockerId}":               "AdminService_GetBlocker",
	"POST /v1/customers/{customerId}/blockers/{blockerId}:answer":       "AdminService_AnswerBlocker",
	"POST /v1/customers/{customerId}/blockers/{blockerId}:overrule":     "AdminService_OverruleAnswer",
	"GET /v1/customers/{customerId}/answers":                            "AdminService_ListAnswers",
	"POST /v1/customers/{customerId}/delegations":                       "AdminService_CreateDelegation",
	"GET /v1/customers/{customerId}/delegations":                        "AdminService_ListDelegations",
	"POST /v1/customers/{customerId}/delegations/{delegationId}:revoke": "AdminService_RevokeDelegation",
	"GET /v1/customers/{customerId}/rules":                              "AdminService_ListRules",
	"POST /v1/customers/{customerId}/rules":                             "AdminService_ProposeRules",
	"POST /v1/customers/{customerId}/rules/{ruleId}:confirm":            "AdminService_ConfirmRule",
	"POST /v1/customers/{customerId}/rules/{ruleId}:reject":             "AdminService_RejectRule",
	"POST /v1/customers/{customerId}/rules/{ruleId}:rollback":           "AdminService_RollBackRule",
	"POST /v1/customers/{customerId}/rules/{ruleId}:remove":             "AdminService_RemoveRule",
	"GET /v1/customers/{customerId}/learned-values":                     "AdminService_ListLearnedValues",
	"POST /v1/customers/{customerId}/learned-values:rollback":           "AdminService_RollBackLearnedValue",
}

// TestOpenAPIListsEveryRoute reads the committed OpenAPI file and checks it
// documents each admin call at the route admin_http.yaml gives it, and
// nothing else.
func TestOpenAPIListsEveryRoute(t *testing.T) {
	raw, err := os.ReadFile("admin.swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Swagger string `json:"swagger"`
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse admin.swagger.json: %v", err)
	}
	if doc.Swagger != "2.0" {
		t.Errorf("swagger %q, want 2.0", doc.Swagger)
	}
	got := make(map[string]string)
	for path, verbs := range doc.Paths {
		for verb, op := range verbs {
			got[strings.ToUpper(verb)+" "+path] = op.OperationID
		}
	}
	for route, op := range routes {
		if got[route] != op {
			t.Errorf("%s has operation %q, want %q", route, got[route], op)
		}
	}
	for route := range got {
		if _, ok := routes[route]; !ok {
			t.Errorf("the file lists %s, which is no admin call's route", route)
		}
	}
}

// TestEveryCallHasARoute checks every method of the service has a route
// in the OpenAPI file, so the file covers every call.
func TestEveryCallHasARoute(t *testing.T) {
	ops := make(map[string]bool)
	for _, op := range routes {
		ops[op] = true
	}
	desc := adminv1.AdminService_ServiceDesc
	for _, m := range desc.Methods {
		if !ops["AdminService_"+m.MethodName] {
			t.Errorf("method %s has no route", m.MethodName)
		}
	}
	if len(desc.Streams) != 0 {
		t.Errorf("the service has %d streams, which the JSON gateway does not serve", len(desc.Streams))
	}
	if len(ops) != len(desc.Methods) {
		t.Errorf("%d operations for %d methods", len(ops), len(desc.Methods))
	}
}
