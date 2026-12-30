package grpctransport

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// testClock is a clock that moves only when the test moves it.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// world is one broker's services on one log in memory, with customer
// "local" configured.
type world struct {
	clock    *testClock
	backend  Backend
	sessions *agentsession.Service
	blockers *blocker.Service
	answers  *answer.Service
	keys     *sealing.Keyring
}

func newWorld(t *testing.T) *world {
	t.Helper()
	store := memory.New()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	signer, err := answer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{clock: &testClock{now: callNow}, keys: keys}
	w.sessions = agentsession.New(store, agentsession.Options{Clock: w.clock.Now})
	w.blockers = blocker.NewService(store, keys, blocker.Options{Clock: w.clock.Now})
	w.answers = answer.NewService(store, keys, signer, answer.ServiceOptions{Clock: w.clock.Now})
	w.backend = Backend{
		Customers: newCustomers(t, store), Sessions: w.sessions, Blockers: w.answers, Clock: w.clock.Now,
	}
	return w
}

// raise raises a blocker of customer "local" at level, with a deadline in
// deadline unless it is zero, and returns its id.
func (w *world) raise(t *testing.T, level, question string, deadline time.Duration) string {
	kind, repo := "ship", "acme/shop"
	t.Helper()
	s, err := w.sessions.Register(t.Context(), agentsession.Agent{Customer: "local", Name: "build-bot", Owner: "ana"}, "")
	if err != nil {
		t.Fatal(err)
	}
	in := blocker.Input{
		SessionID: s.ID, Question: question, Options: []string{"yes", "no"}, HoldsUp: "the release", Level: level, Kind: &kind, Repo: &repo,
		Evidence: []blocker.EvidenceInput{{SeenAt: w.clock.Now().Add(-time.Minute).Format(time.RFC3339), Text: "tests pass"}},
	}
	if deadline != 0 {
		d := w.clock.Now().Add(deadline).Format(time.RFC3339)
		in.Deadline = &d
	}
	r, err := w.blockers.Raise(t.Context(), blocker.Caller{Agent: "build-bot", Customer: "local"}, in)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// answerAs records ana's answer "yes" to blocker id, as the service would
// for any caller.
func (w *world) answerAs(t *testing.T, id string) {
	t.Helper()
	_, err := w.answers.Answer(t.Context(), answer.Given{
		Customer: "local", BlockerID: id, Option: "yes", Reason: "the tests pass",
		By:     answer.PersonAnswerer(anOperator, "https://id.example.test", "ana"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: w.clock.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func blockerIDs(bs []*adminv1.Blocker) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.GetId())
	}
	return out
}

func TestListBlockers(t *testing.T) {
	w := newWorld(t)
	b := w.raise(t, "B", "Rerun?", 0)
	c := w.raise(t, "C", "Roll back?", time.Hour)
	d := w.raise(t, "D", "Ship it?", 10*time.Minute)
	answered := w.raise(t, "C", "Tag it?", 0)
	w.answerAs(t, answered)
	client := startAdmin(t, aViewer, w.backend)

	list := func(req *adminv1.ListBlockersRequest) []*adminv1.Blocker {
		t.Helper()
		req.CustomerId = "local"
		resp, err := client.ListBlockers(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetBlockers()
	}
	all := list(&adminv1.ListBlockersRequest{})
	if got, want := blockerIDs(all), []string{d, c, b, answered}; !slices.Equal(got, want) {
		t.Fatalf("ListBlockers = %v, want the soonest deadline first, then by raise order: %v", got, want)
	}
	first := all[0]
	if first.GetLevel() != adminv1.Level_LEVEL_D || first.GetState() != adminv1.BlockerState_BLOCKER_STATE_OPEN ||
		first.GetAgent() != "build-bot" || first.GetSessionId() == "" ||
		!first.GetRaiseTime().AsTime().Equal(callNow) || !first.GetDeadlineTime().AsTime().Equal(callNow.Add(10*time.Minute)) ||
		first.GetQuestion() != "" {
		t.Errorf("the first blocker = %v, want its clear fields only", first)
	}
	if all[2].GetDeadlineTime() != nil || all[3].GetState() != adminv1.BlockerState_BLOCKER_STATE_ANSWERED {
		t.Errorf("blockers %v", all)
	}

	for _, tc := range []struct {
		name string
		req  *adminv1.ListBlockersRequest
		want []string
	}{
		{"at C or D", &adminv1.ListBlockersRequest{Levels: []adminv1.Level{adminv1.Level_LEVEL_C, adminv1.Level_LEVEL_D}}, []string{d, c, answered}},
		{"open", &adminv1.ListBlockersRequest{States: []adminv1.BlockerState{adminv1.BlockerState_BLOCKER_STATE_OPEN}}, []string{d, c, b}},
		{"answered", &adminv1.ListBlockersRequest{States: []adminv1.BlockerState{adminv1.BlockerState_BLOCKER_STATE_ANSWERED}}, []string{answered}},
		{"due within half an hour", &adminv1.ListBlockersRequest{DeadlineBefore: timestamppb.New(callNow.Add(30 * time.Minute))}, []string{d}},
		{"a page", &adminv1.ListBlockersRequest{PageSize: 1, PageToken: ""}, []string{d}},
	} {
		if got := blockerIDs(list(tc.req)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: ListBlockers = %v, want %v", tc.name, got, tc.want)
		}
	}

	w.clock.Advance(20 * time.Minute)
	past := list(&adminv1.ListBlockersRequest{States: []adminv1.BlockerState{adminv1.BlockerState_BLOCKER_STATE_PAST_DEADLINE}})
	if got := blockerIDs(past); !slices.Equal(got, []string{d}) {
		t.Errorf("past their deadline: %v, want %v", got, []string{d})
	}

	_, err := client.ListBlockers(t.Context(), &adminv1.ListBlockersRequest{CustomerId: "local", Levels: []adminv1.Level{9}})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("ListBlockers of level 9 = %v, want InvalidArgument", err)
	}
}

func TestGetBlocker(t *testing.T) {
	w := newWorld(t)
	open := w.raise(t, "D", "Ship it?", time.Hour)
	done := w.raise(t, "C", "Tag it?", 0)
	w.clock.Advance(time.Minute)
	w.answerAs(t, done)
	client := startAdmin(t, aViewer, w.backend)

	got, err := client.GetBlocker(t.Context(), &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: open})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetId() != open || got.GetQuestion() != "Ship it?" || !slices.Equal(got.GetOptions(), []string{"yes", "no"}) ||
		got.GetHoldsUp() != "the release" || got.GetKind() != "ship" || got.GetRepo() != "acme/shop" || len(got.GetEvidence()) != 1 || got.GetEvidence()[0].GetText() != "tests pass" ||
		!got.GetEvidence()[0].GetSeenTime().AsTime().Equal(callNow.Add(-time.Minute)) || got.GetAnswer() != nil {
		t.Errorf("GetBlocker(open) = %v", got)
	}

	got, err = client.GetBlocker(t.Context(), &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: done})
	if err != nil {
		t.Fatal(err)
	}
	a := got.GetAnswer()
	if got.GetState() != adminv1.BlockerState_BLOCKER_STATE_ANSWERED || a.GetOption() != "yes" ||
		a.GetReason() != "the tests pass" || a.GetAnsweredBy() != anOperator.Name || a.GetAnswererKind() != "person" ||
		a.GetSignInMethod() != "oidc" || !a.GetAnswerTime().AsTime().Equal(callNow.Add(time.Minute)) ||
		a.GetExpireTime() == nil || a.GetKeyId() == "" || a.GetSignature() == "" || a.GetLevel() != adminv1.Level_LEVEL_C {
		t.Errorf("GetBlocker(answered).answer = %v", a)
	}

	_, err = client.GetBlocker(t.Context(), &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: "blk_nope"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("GetBlocker(unknown) = %v, want NotFound", err)
	}
	noRole := startAdmin(t, role.NewIdentity("x", 0), w.backend)
	_, err = noRole.GetBlocker(t.Context(), &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: open})
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("GetBlocker without a role = %v, want PermissionDenied", err)
	}
}
