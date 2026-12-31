package grpctransport

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// An operator overrules the answer they read, and no other.
func TestOverruleAnswer(t *testing.T) {
	w := newWorld(t)
	id := w.raise(t, "D", "Ship it?", time.Hour)
	fresh := func() adminv1.AdminServiceClient {
		return startAdmin(t, signedIn(role.LevelD, w.clock.Now()), w.backend)
	}
	overrule := func(option, signature string) *adminv1.OverruleAnswerRequest {
		return &adminv1.OverruleAnswerRequest{CustomerId: "local", BlockerId: id, Signature: signature, Option: option, Reason: "it broke"}
	}
	if _, err := fresh().OverruleAnswer(t.Context(), overrule("no", "")); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("with no answer yet: OverruleAnswer = %v, want FailedPrecondition", err)
	}
	first, err := fresh().AnswerBlocker(t.Context(), answerReq(id))
	if err != nil {
		t.Fatal(err)
	}

	// The deadline does not matter.
	w.clock.Advance(2 * time.Hour)
	read := first.GetSignature()
	stale := startAdmin(t, signedIn(role.LevelD, w.clock.Now().Add(-time.Hour)), w.backend)
	for _, tc := range []struct {
		name   string
		client adminv1.AdminServiceClient
		req    *adminv1.OverruleAnswerRequest
		want   codes.Code
	}{
		{"an admin", startAdmin(t, role.NewIdentity("root", 0, role.Admin), w.backend), overrule("no", read), codes.PermissionDenied},
		{"an operator up to C", startAdmin(t, signedIn(role.LevelC, w.clock.Now()), w.backend), overrule("no", read), codes.PermissionDenied},
		{"an old sign-in", stale, overrule("no", read), codes.Unauthenticated},
		{"no answer named", fresh(), overrule("no", ""), codes.FailedPrecondition},
		{"another answer named", fresh(), overrule("no", read+"x"), codes.FailedPrecondition},
		{"an answer that says the same", fresh(), overrule("yes", read), codes.InvalidArgument},
		{"an option it does not offer", fresh(), overrule("maybe", read), codes.InvalidArgument},
	} {
		if _, err := tc.client.OverruleAnswer(t.Context(), tc.req); status.Code(err) != tc.want {
			t.Errorf("%s: OverruleAnswer = %v, want %v", tc.name, err, tc.want)
		}
	}

	second, err := fresh().OverruleAnswer(t.Context(), overrule("no", read))
	if err != nil {
		t.Fatal(err)
	}
	if second.GetOption() != "no" || second.GetReason() != "it broke" || second.GetAnsweredBy() != "ana@example.test" ||
		second.GetSignature() == read {
		t.Errorf("OverruleAnswer = %v", second)
	}
	b, err := fresh().GetBlocker(t.Context(), &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: id})
	if err != nil || b.GetAnswer().GetSignature() != second.GetSignature() {
		t.Errorf("the blocker's answer is then %v, %v", b.GetAnswer(), err)
	}
	// Whoever read the first answer may not overrule the second by it.
	if _, err := fresh().OverruleAnswer(t.Context(), overrule("yes", read)); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("overruling an answer that is gone = %v, want FailedPrecondition", err)
	}
}
