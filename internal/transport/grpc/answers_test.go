package grpctransport

import (
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// signedIn is an operator up to top, signed in with OIDC at at.
func signedIn(top role.Level, at time.Time) role.Identity {
	return role.NewIdentity("ana@example.test", top, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: at,
	})
}

func answerReq(id string) *adminv1.AnswerBlockerRequest {
	return &adminv1.AnswerBlockerRequest{CustomerId: "local", BlockerId: id, Option: "yes", Reason: "the tests pass"}
}

func TestAnswerBlocker(t *testing.T) {
	w := newWorld(t)
	id := w.raise(t, "D", "Ship it?", time.Hour)
	w.clock.Advance(time.Minute)
	client := startAdmin(t, signedIn(role.LevelD, w.clock.Now().Add(-5*time.Minute)), w.backend)

	req := answerReq(id)
	req.Ttl = durationpb.New(time.Hour)
	got, err := client.AnswerBlocker(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	now := callNow.Add(time.Minute)
	if got.GetBlockerId() != id || got.GetLevel() != adminv1.Level_LEVEL_D || got.GetOption() != "yes" ||
		got.GetReason() != "the tests pass" || got.GetAnsweredBy() != "ana@example.test" ||
		got.GetAnswererKind() != "person" || got.GetSignInMethod() != "oidc" ||
		!got.GetSignInTime().AsTime().Equal(now.Add(-5*time.Minute)) || !got.GetAnswerTime().AsTime().Equal(now) ||
		!got.GetExpireTime().AsTime().Equal(now.Add(time.Hour)) || got.GetSignature() == "" || got.GetKeyId() == "" {
		t.Errorf("AnswerBlocker = %v", got)
	}

	answers, err := client.ListAnswers(t.Context(), &adminv1.ListAnswersRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if as := answers.GetAnswers(); len(as) != 1 || as[0].GetBlockerId() != id || as[0].GetSignature() != got.GetSignature() {
		t.Errorf("ListAnswers = %v", as)
	}
	if _, err := client.AnswerBlocker(t.Context(), answerReq(id)); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("answering again = %v, want FailedPrecondition", err)
	}
}

func TestAnswerBlockerOnTheLocalSocket(t *testing.T) {
	w := newWorld(t)
	id := w.raise(t, "D", "Ship it?", 0)
	owner := role.LocalOwner("uid=1000").WithSignIn(role.SignIn{
		Method: role.SignInLocalSocket, Issuer: "local", Subject: "1000", At: w.clock.Now(),
	})
	got, err := startAdmin(t, owner, w.backend).AnswerBlocker(t.Context(), answerReq(id))
	if err != nil {
		t.Fatal(err)
	}
	if got.GetSignInMethod() != "local-socket" || got.GetAnswererKind() != "person" {
		t.Errorf("AnswerBlocker = %v", got)
	}
}

func TestAnswerBlockerNeedsAFreshSignInForCAndD(t *testing.T) {
	w := newWorld(t)
	b := w.raise(t, "B", "Rerun?", 0)
	c := w.raise(t, "C", "Roll back?", 0)
	stale := startAdmin(t, signedIn(role.LevelD, w.clock.Now().Add(-11*time.Minute)), w.backend)

	_, err := stale.AnswerBlocker(t.Context(), answerReq(c))
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("level C with a sign-in 11 minutes old = %v, want Unauthenticated", err)
	}
	if _, err := stale.AnswerBlocker(t.Context(), answerReq(b)); err != nil {
		t.Errorf("level B with a sign-in 11 minutes old = %v, want it answered", err)
	}

	w.backend.FreshSignIn = time.Hour
	if _, err := startAdmin(t, signedIn(role.LevelD, w.clock.Now().Add(-30*time.Minute)), w.backend).
		AnswerBlocker(t.Context(), answerReq(c)); err != nil {
		t.Errorf("level C with a sign-in 30 minutes old, an hour allowed = %v", err)
	}
}

func TestAnswerBlockerRefusals(t *testing.T) {
	w := newWorld(t)
	d := w.raise(t, "D", "Ship it?", 10*time.Minute)
	c := w.raise(t, "C", "Roll back?", 0)
	now := w.clock.Now()
	noTime := role.NewIdentity("ana@example.test", role.LevelD, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana",
	})
	for _, tc := range []struct {
		name string
		id   role.Identity
		req  *adminv1.AnswerBlockerRequest
		want codes.Code
	}{
		{"an operator up to C, at D", signedIn(role.LevelC, now), answerReq(d), codes.PermissionDenied},
		{"an admin", role.NewIdentity("root", role.LevelD, role.Admin), answerReq(c), codes.PermissionDenied},
		{"an admin who is an operator", role.NewIdentity("root", role.LevelD, role.Admin, role.Operator), answerReq(c), codes.PermissionDenied},
		{"a viewer", aViewer, answerReq(c), codes.PermissionDenied},
		{"a sign-in of unknown time", noTime, answerReq(c), codes.Unauthenticated},
		{"no sign-in", role.NewIdentity("ana@example.test", role.LevelD, role.Operator), answerReq(c), codes.Unauthenticated},
		{"an unknown blocker", signedIn(role.LevelD, now), answerReq("blk_nope"), codes.NotFound},
		{"an option it does not offer", signedIn(role.LevelD, now), &adminv1.AnswerBlockerRequest{
			CustomerId: "local", BlockerId: c, Option: "maybe",
		}, codes.InvalidArgument},
		{"a time to live over a week", signedIn(role.LevelD, now), &adminv1.AnswerBlockerRequest{
			CustomerId: "local", BlockerId: c, Option: "yes", Ttl: durationpb.New(8 * 24 * time.Hour),
		}, codes.InvalidArgument},
	} {
		_, err := startAdmin(t, tc.id, w.backend).AnswerBlocker(t.Context(), tc.req)
		if status.Code(err) != tc.want {
			t.Errorf("%s: AnswerBlocker = %v, want %v", tc.name, err, tc.want)
		}
	}

	w.clock.Advance(10 * time.Minute)
	_, err := startAdmin(t, signedIn(role.LevelD, w.clock.Now()), w.backend).AnswerBlocker(t.Context(), answerReq(d))
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("past the deadline: AnswerBlocker = %v, want FailedPrecondition", err)
	}
}

// An answer whose text was removed keeps none of the others from the list.
func TestListAnswersWithARemovedOne(t *testing.T) {
	w := newWorld(t)
	gone, kept := w.raise(t, "C", "Roll back?", 0), w.raise(t, "C", "Tag it?", 0)
	w.answerAs(t, gone)
	w.answerAs(t, kept)
	if err := w.keys.RemoveRecord(t.Context(), "local", gone); err != nil {
		t.Fatal(err)
	}
	resp, err := startAdmin(t, aViewer, w.backend).ListAnswers(t.Context(), &adminv1.ListAnswersRequest{CustomerId: "local"})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.GetAnswers()
	if len(got) != 2 || got[0].GetBlockerId() != gone || got[0].GetLevel() != adminv1.Level_LEVEL_C || got[0].GetOption() != "" ||
		got[1].GetBlockerId() != kept || got[1].GetOption() != "yes" {
		t.Errorf("ListAnswers = %v", got)
	}
}

func TestListAnswersInTheOrderGiven(t *testing.T) {
	w := newWorld(t)
	first := w.raise(t, "C", "Roll back?", 0)
	second := w.raise(t, "C", "Tag it?", 0)
	w.raise(t, "C", "Open?", 0)
	w.answerAs(t, second)
	w.answerAs(t, first)
	client := startAdmin(t, aViewer, w.backend)

	resp, err := client.ListAnswers(t.Context(), &adminv1.ListAnswersRequest{CustomerId: "local", PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	rest, err := client.ListAnswers(t.Context(), &adminv1.ListAnswersRequest{
		CustomerId: "local", PageToken: resp.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range append(resp.GetAnswers(), rest.GetAnswers()...) {
		got = append(got, a.GetBlockerId())
	}
	if want := []string{second, first}; !slices.Equal(got, want) {
		t.Errorf("ListAnswers = %v, want %v", got, want)
	}
}
