package grpctransport

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// call calls method of client with req, by the method's name.
func call(t *testing.T, client adminv1.AdminServiceClient, method string, req proto.Message) (proto.Message, error) {
	t.Helper()
	out := reflect.ValueOf(client).MethodByName(method).Call([]reflect.Value{reflect.ValueOf(t.Context()), reflect.ValueOf(req)})
	err, _ := out[1].Interface().(error)
	reply, _ := out[0].Interface().(proto.Message)
	return reply, err
}

// A caller whose roles count for one customer reads and changes nothing of
// another's through the admin API: not by naming it, and not by an id of
// the other's under their own. The test takes every method there is: a new
// one is either about a customer it names, or listed here with a reason.
func TestNoMethodReachesAnotherCustomer(t *testing.T) {
	const mark = "zebra"
	w := newWorld(t)
	w.backend.Delegations = delegation.NewService(memory.New(), delegation.Options{Clock: w.clock.Now,
		Registered: func(eventlog.CustomerID, string) bool { return true }})
	w.backend.Rules = rules.NewService(memory.New(), w.keys, rules.Options{Clock: w.clock.Now})
	values := learned.NewService(memory.New(), w.clock.Now)
	w.backend.Learned = values
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		if _, err := w.backend.Customers.Create(t.Context(), anAdmin, c); err != nil {
			t.Fatal(err)
		}
	}
	s, err := w.sessions.Register(t.Context(), agentsession.Agent{Customer: "globex", Name: mark + "-bot", Owner: "gil"}, mark)
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.blockers.Raise(t.Context(), blocker.Caller{Agent: mark + "-bot", Customer: "globex"}, blocker.Input{SessionID: s.ID,
		Question: "Shall the " + mark + " ship?", Options: []string{"yes", "no"}, HoldsUp: mark, Level: "A",
		Evidence: []blocker.EvidenceInput{{SeenAt: callNow.Add(-time.Minute).Format(time.RFC3339), Text: mark}}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := w.backend.Delegations.Delegate(t.Context(), anAdmin, delegation.Request{Customer: "globex", Agent: mark + "-bot",
		MaxLevel: blocker.LevelC, Scope: delegation.Scope{Agents: []string{"build-bot"}}, ExpiresAt: callNow.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.backend.Rules.Propose(t.Context(), anAdmin, "globex", []rules.Rule{{Kind: mark, Repo: mark, Options: []string{"yes", "no"}, Answer: "yes"}}); err != nil {
		t.Fatal(err)
	}
	theirs, err := w.backend.Rules.List(t.Context(), "globex")
	if err != nil || len(theirs) != 1 {
		t.Fatalf("globex's rules = %v, %v", theirs, err)
	}
	if _, err := values.Put(t.Context(), "globex", lease.SizesLoop, []learned.New{{Of: []string{mark}, Data: lease.Room{}, Runs: 5, Why: mark}}); err != nil {
		t.Fatal(err)
	}

	// What a method takes besides the customer, with ids of globex's.
	fill := func(req proto.Message, customer string) {
		m := req.ProtoReflect()
		fields := m.Descriptor().Fields()
		for name, v := range map[string]string{"customer_id": customer, "blocker_id": b.ID, "delegation_id": d.ID, "rule_id": theirs[0].ID, "loop": lease.SizesLoop, "option": "yes",
			"reason": "x", "agent": mark + "-bot"} {
			if f := fields.ByName(protoreflect.Name(name)); f != nil {
				m.Set(f, protoreflect.ValueOfString(v))
			}
		}
		if r, ok := req.(*adminv1.CreateDelegationRequest); ok {
			r.MaxLevel, r.Agents, r.ExpireTime = adminv1.Level_LEVEL_C, []string{"build-bot"}, timestamppb.New(callNow.Add(time.Hour))
		}
		if r, ok := req.(*adminv1.RollBackLearnedValueRequest); ok {
			r.Of, r.Version = []string{mark}, 1
		}
		if r, ok := req.(*adminv1.DecideRuleRequest); ok {
			r.Version = 1
		}
	}
	// The methods that are about no one customer, and what a caller of one
	// customer gets.
	others := map[string]codes.Code{"Health": codes.OK, "Version": codes.OK, "ListCustomers": codes.OK}

	for _, grants := range [][]role.Grant{
		{{Group: "g", Roles: []role.Role{role.Admin, role.Auditor}, Customers: []string{"acme"}}},
		{{Group: "g", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelD, Customers: []string{"acme"}}},
	} {
		roles, err := role.NewMapping(grants)
		if err != nil {
			t.Fatal(err)
		}
		at := role.SignIn{Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: callNow}
		client := startAdmin(t, roles.Identity("ana@example.test", []string{"g"}).WithSignIn(at), w.backend)
		methods := adminv1.File_dispatchyard_admin_v1_admin_proto.Services().Get(0).Methods()
		for i := range methods.Len() {
			name := string(methods.Get(i).Name())
			fn := reflect.ValueOf(client).MethodByName(name)
			newReq := func(customer string) proto.Message {
				req := reflect.New(fn.Type().In(1).Elem()).Interface().(proto.Message)
				fill(req, customer)
				return req
			}
			_, about := newReq("globex").(interface{ GetCustomerId() string })
			want, listed := others[name]
			if about == listed {
				t.Fatalf("%s: about a customer %v, listed as about none %v", name, about, listed)
			}
			if about {
				want = codes.PermissionDenied
			}
			reply, err := call(t, client, name, newReq("globex"))
			if status.Code(err) != want || strings.Contains(prototext.Format(reply), mark) || strings.Contains(prototext.Format(reply), "globex") {
				t.Errorf("%v: %s of globex = %v, %v, want %v", grants[0].Roles, name, reply, err, want)
			}
			if !about || name == "CreateCustomer" || name == "CreateDelegation" {
				continue
			}
			reply, err = call(t, client, name, newReq("acme"))
			if strings.Contains(prototext.Format(reply), mark) || err != nil && strings.Contains(err.Error(), mark) {
				t.Errorf("%v: %s with globex's ids under acme = %v, %v", grants[0].Roles, name, reply, err)
			}
			if name != "ListDelegations" && strings.HasPrefix(name, "List") != (err == nil) {
				t.Errorf("%v: %s with globex's ids under acme: %v", grants[0].Roles, name, err)
			}
		}
		// Their own customer they reach, and see alone in the list.
		if _, err := client.ListBlockers(t.Context(), &adminv1.ListBlockersRequest{CustomerId: "acme"}); err != nil {
			t.Errorf("%v: acme's blockers: %v", grants[0].Roles, err)
		}
		all, err := client.ListCustomers(t.Context(), &adminv1.ListCustomersRequest{})
		if ids := customerIDs(all.GetCustomers()); err != nil || len(ids) != 1 || ids[0] != "acme" {
			t.Errorf("%v: the customers = %v, %v, want acme alone", grants[0].Roles, ids, err)
		}
	}
}
