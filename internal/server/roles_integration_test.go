//go:build integration

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// signedInAs names every caller as id.
type signedInAs struct{ id role.Identity }

func (s signedInAs) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	return role.NewContext(ctx, s.id), nil
}

// aViewer names every caller as a viewer, for tests about something else.
var aViewer = signedInAs{role.NewIdentity("viewer", 0, role.Viewer)}

// ownerAuth is local mode's authenticator for this test process's user.
func ownerAuth() grpctransport.LocalOwner {
	return grpctransport.LocalOwner{UID: uint32(os.Geteuid())} //nolint:gosec // a test on a POSIX system
}

// saysWhoItIs names each caller as its Authorization says: "Test", then
// its roles separated by commas, or "-" for none, then its highest level or
// "-": the authorization metadata, which the JSON gateway fills from the
// Authorization header. A caller without one is not signed in. It is
// for tests only: a real authenticator never takes a caller's word for who
// they are.
type saysWhoItIs struct{}

func (saysWhoItIs) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) != 1 {
		return nil, errors.New("not signed in")
	}
	f := strings.Fields(vals[0])
	if len(f) != 3 || f[0] != "Test" {
		return nil, errors.New("not signed in")
	}
	var roles []role.Role
	for _, name := range strings.Split(f[1], ",") {
		if name == "-" {
			continue
		}
		r, err := role.ParseRole(name)
		if err != nil {
			return nil, err
		}
		roles = append(roles, r)
	}
	level, _ := role.ParseLevel(f[2])
	return role.NewContext(ctx, role.NewIdentity("test", level, roles...)), nil
}

// authorization is the Authorization value saysWhoItIs reads for p.
func (p persona) authorization() string {
	level := p.level
	if level == "" {
		level = "-"
	}
	return "Test " + p.roles + " " + level
}

// persona is a caller in the table: signed in with roles and a level, or
// not signed in when roles is "".
type persona struct {
	name, roles, level string
}

var personas = []persona{
	{name: "no sign-in"},
	{name: "no role", roles: "-"},
	{name: "viewer", roles: "viewer"},
	{name: "operator", roles: "operator", level: "D"},
	{name: "admin", roles: "admin"},
	{name: "auditor", roles: "auditor"},
	{name: "admin and operator", roles: "admin,operator", level: "D"},
}

// endpoint is one admin API method, by gRPC and by its JSON route, with the
// personas allowed to call it. An allowed persona gets okCode, OK when not
// set, which for a call that changes something is a refusal by the domain
// (such as a customer that exists already), so every persona's call can
// be repeated and the table shows only who is let through.
type endpoint struct {
	method  string
	route   string // "GET /v1/health", parameters named as in the OpenAPI file
	body    string // the JSON request body; none when empty
	call    func(context.Context, adminv1.AdminServiceClient) error
	allowed []string
	okCode  codes.Code
}

// endpoints is every admin API method. TestIntegrationEveryEndpointHasARow
// fails when one is missing.
var endpoints = []endpoint{
	{
		method: adminv1.AdminService_Health_FullMethodName, route: "GET /v1/health",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.Health(ctx, &adminv1.HealthRequest{})
			return err
		},
		allowed: []string{"no sign-in", "no role", "viewer", "operator", "admin", "auditor", "admin and operator"},
	},
	{
		method: adminv1.AdminService_Version_FullMethodName, route: "GET /v1/version",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.Version(ctx, &adminv1.VersionRequest{})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_CreateCustomer_FullMethodName, route: "POST /v1/customers",
		body: `{"customer_id": "local"}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.CreateCustomer(ctx, &adminv1.CreateCustomerRequest{CustomerId: "local"})
			return err
		},
		allowed: admins, okCode: codes.AlreadyExists,
	},
	{
		method: adminv1.AdminService_ListCustomers_FullMethodName, route: "GET /v1/customers",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListCustomers(ctx, &adminv1.ListCustomersRequest{})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_ListAgents_FullMethodName, route: "GET /v1/customers/{customerId}/agents",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListAgents(ctx, &adminv1.ListAgentsRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_ListSessions_FullMethodName, route: "GET /v1/customers/{customerId}/sessions",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListSessions(ctx, &adminv1.ListSessionsRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_ListBlockers_FullMethodName, route: "GET /v1/customers/{customerId}/blockers",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListBlockers(ctx, &adminv1.ListBlockersRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_GetBlocker_FullMethodName, route: "GET /v1/customers/{customerId}/blockers/{blockerId}",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.GetBlocker(ctx, &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: noBlocker})
			return err
		},
		allowed: readers, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_AnswerBlocker_FullMethodName, route: "POST /v1/customers/{customerId}/blockers/{blockerId}:answer",
		body: `{"option": "yes"}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.AnswerBlocker(ctx, &adminv1.AnswerBlockerRequest{CustomerId: "local", BlockerId: noBlocker, Option: "yes"})
			return err
		},
		allowed: operators, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_OverruleAnswer_FullMethodName, route: "POST /v1/customers/{customerId}/blockers/{blockerId}:overrule",
		body: `{"option": "yes"}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.OverruleAnswer(ctx, &adminv1.OverruleAnswerRequest{CustomerId: "local", BlockerId: noBlocker, Option: "yes"})
			return err
		},
		allowed: operators, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_ListAnswers_FullMethodName, route: "GET /v1/customers/{customerId}/answers",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListAnswers(ctx, &adminv1.ListAnswersRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		// No agent is registered in local mode, so an admin's delegation is
		// refused as invalid.
		method: adminv1.AdminService_CreateDelegation_FullMethodName, route: "POST /v1/customers/{customerId}/delegations",
		body: `{"agent": "lead-bot", "max_level": "LEVEL_C", "agents": ["build-bot"], "expire_time": "2099-01-01T00:00:00Z"}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.CreateDelegation(ctx, &adminv1.CreateDelegationRequest{
				CustomerId: "local", Agent: "lead-bot", MaxLevel: adminv1.Level_LEVEL_C, Agents: []string{"build-bot"},
				ExpireTime: timestamppb.New(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)),
			})
			return err
		},
		allowed: admins, okCode: codes.InvalidArgument,
	},
	{
		method: adminv1.AdminService_ListDelegations_FullMethodName, route: "GET /v1/customers/{customerId}/delegations",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListDelegations(ctx, &adminv1.ListDelegationsRequest{CustomerId: "local"})
			return err
		},
		allowed: admins,
	},
	{
		method: adminv1.AdminService_RevokeDelegation_FullMethodName, route: "POST /v1/customers/{customerId}/delegations/{delegationId}:revoke",
		body: `{}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.RevokeDelegation(ctx, &adminv1.RevokeDelegationRequest{CustomerId: "local", DelegationId: noDelegation})
			return err
		},
		allowed: admins, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_ListRules_FullMethodName, route: "GET /v1/customers/{customerId}/rules",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListRules(ctx, &adminv1.ListRulesRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_ProposeRules_FullMethodName, route: "POST /v1/customers/{customerId}/rules",
		body: `{"rules": [{"kind": "retry", "repo": "acme/shop", "options": ["yes", "no"], "answer": "yes"}]}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ProposeRules(ctx, &adminv1.ProposeRulesRequest{CustomerId: "local", Rules: []*adminv1.RuleText{
				{Kind: "retry", Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "yes"}}})
			return err
		},
		allowed: ruleKeepers,
	},
	{
		// The table's operator has no sign-in time, which this needs.
		method: adminv1.AdminService_ConfirmRule_FullMethodName, route: "POST /v1/customers/{customerId}/rules/{ruleId}:confirm",
		body: `{"version": 1}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ConfirmRule(ctx, &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: noRule, Version: 1})
			return err
		},
		allowed: operators, okCode: codes.Unauthenticated,
	},
	{
		method: adminv1.AdminService_RejectRule_FullMethodName, route: "POST /v1/customers/{customerId}/rules/{ruleId}:reject",
		body: `{"version": 1}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.RejectRule(ctx, &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: noRule, Version: 1})
			return err
		},
		allowed: ruleKeepers, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_RollBackRule_FullMethodName, route: "POST /v1/customers/{customerId}/rules/{ruleId}:rollback",
		body: `{"version": 1}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.RollBackRule(ctx, &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: noRule, Version: 1})
			return err
		},
		allowed: operators, okCode: codes.Unauthenticated,
	},
	{
		method: adminv1.AdminService_RemoveRule_FullMethodName, route: "POST /v1/customers/{customerId}/rules/{ruleId}:remove",
		body: `{"version": 1}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.RemoveRule(ctx, &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: noRule, Version: 1})
			return err
		},
		allowed: ruleKeepers, okCode: codes.NotFound,
	},
	{
		method: adminv1.AdminService_ListLearnedValues_FullMethodName, route: "GET /v1/customers/{customerId}/learned-values",
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.ListLearnedValues(ctx, &adminv1.ListLearnedValuesRequest{CustomerId: "local"})
			return err
		},
		allowed: readers,
	},
	{
		method: adminv1.AdminService_RollBackLearnedValue_FullMethodName, route: "POST /v1/customers/{customerId}/learned-values:rollback",
		body: `{"loop": "sizes", "of": ["render"], "version": 1}`,
		call: func(ctx context.Context, c adminv1.AdminServiceClient) error {
			_, err := c.RollBackLearnedValue(ctx, &adminv1.RollBackLearnedValueRequest{CustomerId: "local", Loop: "sizes", Of: []string{"render"}, Version: 1})
			return err
		},
		allowed: admins, okCode: codes.FailedPrecondition,
	},
}

// startServerWithLog runs a server like startServer, with an event log in
// memory, keys and an answer signer, so every admin call has its service.
func startServerWithLog(t *testing.T, auth grpctransport.Authenticator) *running {
	t.Helper()
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return startServerWith(t, auth, AgentSessions{Store: memory.New(), Keys: testKeys(t), Signer: signer})
}

// noBlocker is the blocker the rows ask about; it does not exist, so a call
// let through is refused by the domain, as NotFound.
const noBlocker = "blk_none"

// noDelegation is the delegation the rows revoke; it does not exist either.
const noDelegation = "dlg_none"

// noRule is the rule the rows decide about; it does not exist either.
const noRule = "rule_none"

// pathParams fills in a route's parameters as every row's call does.
var pathParams = strings.NewReplacer("{customerId}", "local", "{blockerId}", noBlocker, "{delegationId}", noDelegation, "{ruleId}", noRule)

// The personas allowed each kind of call.
var (
	readers   = []string{"viewer", "operator", "admin", "admin and operator"}
	admins    = []string{"admin", "admin and operator"}
	operators = []string{"operator"}
	// ruleKeepers propose, reject and remove rules.
	ruleKeepers = []string{"operator", "admin", "admin and operator"}
)

// TestIntegrationEveryEndpointAgainstEveryRole calls every admin API method,
// over gRPC and over the JSON gateway, as every persona, and checks who is
// let through: a caller not signed in gets Unauthenticated (401), one
// signed in without the role PermissionDenied (403).
func TestIntegrationEveryEndpointAgainstEveryRole(t *testing.T) {
	r := startServerWithLog(t, saysWhoItIs{})
	for _, e := range endpoints {
		for _, p := range personas {
			t.Run(e.route+" as "+p.name, func(t *testing.T) {
				wantCode := e.okCode
				wantHTTP := runtime.HTTPStatusFromCode(wantCode)
				switch {
				case slices.Contains(e.allowed, p.name):
				case p.roles == "":
					wantCode, wantHTTP = codes.Unauthenticated, http.StatusUnauthorized
				default:
					wantCode, wantHTTP = codes.PermissionDenied, http.StatusForbidden
				}

				ctx := t.Context()
				if p.roles != "" {
					ctx = metadata.AppendToOutgoingContext(ctx, "authorization", p.authorization())
				}
				if got := status.Code(e.call(ctx, r.admin)); got != wantCode {
					t.Errorf("gRPC %s = %v, want %v", e.method, got, wantCode)
				}

				verb, path, _ := strings.Cut(e.route, " ")
				path = pathParams.Replace(path)
				var body io.Reader
				if e.body != "" {
					body = strings.NewReader(e.body)
				}
				req, err := http.NewRequestWithContext(t.Context(), verb, "http://"+r.addrs.HTTP+path, body)
				if err != nil {
					t.Fatal(err)
				}
				if p.roles != "" {
					req.Header.Set("Authorization", p.authorization())
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != wantHTTP {
					t.Errorf("%s = %d, want %d", e.route, resp.StatusCode, wantHTTP)
				}
			})
		}
	}
}

// TestIntegrationEveryEndpointHasARow fails when the admin API has a method
// or a JSON route the table above does not test.
func TestIntegrationEveryEndpointHasARow(t *testing.T) {
	methods := make(map[string]bool)
	routes := make(map[string]bool)
	for _, e := range endpoints {
		methods[e.method], routes[e.route] = true, true
	}
	desc := adminv1.AdminService_ServiceDesc
	for _, m := range desc.Methods {
		if name := "/" + desc.ServiceName + "/" + m.MethodName; !methods[name] {
			t.Errorf("method %s has no row in endpoints", name)
		}
	}
	for _, s := range desc.Streams {
		if name := "/" + desc.ServiceName + "/" + s.StreamName; !methods[name] {
			t.Errorf("stream %s has no row in endpoints", name)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "dispatchyard", "admin", "v1", "admin.swagger.json"))
	if err != nil {
		t.Fatal(err)
	}
	var api struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &api); err != nil {
		t.Fatal(err)
	}
	n := 0
	for path, verbs := range api.Paths {
		for verb := range verbs {
			n++
			if route := strings.ToUpper(verb) + " " + path; !routes[route] {
				t.Errorf("route %s has no row in endpoints", route)
			}
		}
	}
	if n != len(endpoints) {
		t.Errorf("the OpenAPI file has %d routes and endpoints %d rows", n, len(endpoints))
	}
}

// TestIntegrationLocalOwnerOnlyOnTheSocket runs local mode's authenticator:
// the owner, calling through the socket, is the operator; a caller on the
// loopback ports is no one, so only Health answers there.
func TestIntegrationLocalOwnerOnlyOnTheSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "run", "dy.sock")
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", SocketPath: sock, Version: "v1",
			Authenticator: ownerAuth(), Ready: func(a Addrs) { ready <- a },
		})
	}()
	var addrs Addrs
	select {
	case addrs = <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	dial := func(target string) adminv1.AdminServiceClient {
		conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return adminv1.NewAdminServiceClient(conn)
	}

	owner := dial("unix:" + sock)
	if _, err := owner.Version(t.Context(), &adminv1.VersionRequest{}); err != nil {
		t.Errorf("Version over the socket = %v, want it answered", err)
	}
	loopback := dial(addrs.GRPC)
	if _, err := loopback.Health(t.Context(), &adminv1.HealthRequest{}); err != nil {
		t.Errorf("Health over TCP = %v, want it answered", err)
	}
	if _, err := loopback.Version(t.Context(), &adminv1.VersionRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("Version over TCP = %v, want Unauthenticated", err)
	}
	if code, body := getJSON(t, "http://"+addrs.HTTP+"/v1/version"); code != http.StatusUnauthorized {
		t.Errorf("GET /v1/version = %d %v, want 401", code, body)
	}
	if code, body := getJSON(t, "http://"+addrs.HTTP+"/v1/health"); code != http.StatusOK {
		t.Errorf("GET /v1/health = %d %v, want 200", code, body)
	}
}
