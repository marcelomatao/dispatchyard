package grpctransport

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var aViewer = role.NewIdentity("vi@example.test", 0, role.Viewer)

func TestAgentsAndSessions(t *testing.T) {
	store := memory.New()
	sessions := agentsession.New(store, agentsession.Options{
		Clock: func() time.Time { return callNow }, HeartbeatEvery: 30 * time.Second,
	})
	for _, a := range []agentsession.Agent{
		{Customer: "local", Name: "build-bot", Owner: "ana"},
		{Customer: "local", Name: "build-bot", Owner: "ana"},
		{Customer: "local", Name: "docs-bot", Owner: "bo"},
	} {
		if _, err := sessions.Register(t.Context(), a, "work"); err != nil {
			t.Fatal(err)
		}
	}
	client := startAdmin(t, aViewer, Backend{Customers: newCustomers(t, store), Sessions: sessions})

	agents, err := client.ListAgents(t.Context(), &adminv1.ListAgentsRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if got := agents.GetAgents(); len(got) != 2 || got[0].GetName() != "build-bot" || got[0].GetOwner() != "ana" ||
		got[0].GetLiveSessions() != 2 || got[0].GetStaleSessions() != 0 || got[1].GetName() != "docs-bot" {
		t.Errorf("ListAgents = %v", got)
	}

	all, err := client.ListSessions(t.Context(), &adminv1.ListSessionsRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.GetSessions()) != 3 {
		t.Fatalf("ListSessions = %v", all.GetSessions())
	}
	s := all.GetSessions()[0]
	if s.GetId() == "" || s.GetAgent() != "build-bot" || s.GetOwner() != "ana" || s.GetLabel() != "work" ||
		s.GetHeartbeatInterval().AsDuration() != 30*time.Second || !s.GetRegisterTime().AsTime().Equal(callNow) ||
		!s.GetLastSeenTime().AsTime().Equal(callNow) || !s.GetStaleTime().AsTime().After(callNow) || s.GetStale() {
		t.Errorf("the first session = %v", s)
	}
	docs, err := client.ListSessions(t.Context(), &adminv1.ListSessionsRequest{CustomerId: "local", Agent: "docs-bot"})
	if err != nil {
		t.Fatal(err)
	}
	if got := docs.GetSessions(); len(got) != 1 || got[0].GetAgent() != "docs-bot" {
		t.Errorf("ListSessions of docs-bot = %v", got)
	}
	page1, err := client.ListSessions(t.Context(), &adminv1.ListSessionsRequest{CustomerId: "local", PageSize: 2})
	if err != nil || len(page1.GetSessions()) != 2 || page1.GetNextPageToken() == "" {
		t.Errorf("the first page = %v, %v", page1, err)
	}
}

func TestAgentsAndSessionsRefusals(t *testing.T) {
	store := memory.New()
	backend := Backend{Customers: newCustomers(t, store), Sessions: agentsession.New(store, agentsession.Options{})}
	client := startAdmin(t, aViewer, backend)
	for _, tc := range []struct {
		customer string
		want     codes.Code
	}{{"", codes.InvalidArgument}, {"globex", codes.NotFound}} {
		if _, err := client.ListAgents(t.Context(), &adminv1.ListAgentsRequest{CustomerId: tc.customer}); status.Code(err) != tc.want {
			t.Errorf("ListAgents(%q) = %v, want %v", tc.customer, err, tc.want)
		}
		if _, err := client.ListSessions(t.Context(), &adminv1.ListSessionsRequest{CustomerId: tc.customer}); status.Code(err) != tc.want {
			t.Errorf("ListSessions(%q) = %v, want %v", tc.customer, err, tc.want)
		}
	}
	noRole := startAdmin(t, role.NewIdentity("x", 0), backend)
	if _, err := noRole.ListAgents(t.Context(), &adminv1.ListAgentsRequest{CustomerId: "local"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("ListAgents without a role = %v, want PermissionDenied", err)
	}
	noSessions := startAdmin(t, aViewer, Backend{Customers: backend.Customers})
	if _, err := noSessions.ListSessions(t.Context(), &adminv1.ListSessionsRequest{CustomerId: "local"}); status.Code(err) != codes.Unavailable {
		t.Errorf("ListSessions without sessions = %v, want Unavailable", err)
	}
}
