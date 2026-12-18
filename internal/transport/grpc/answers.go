package grpctransport

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// signInMethods are the sign-in methods of a person's identity as an
// answer records them.
var signInMethods = map[role.SignInMethod]answer.Method{
	role.SignInOIDC:        answer.OIDC,
	role.SignInLocalSocket: answer.LocalSocket,
}

// AnswerBlocker answers a blocker as the calling person: an operator up
// to the blocker's level, whose sign-in time is known and, for levels C
// and D, recent.
func (a *adminService) AnswerBlocker(ctx context.Context, req *adminv1.AnswerBlockerRequest) (*adminv1.Answer, error) {
	c, err := a.blockersOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	_, s, err := a.backend.Blockers.Blocker(ctx, c, req.GetBlockerId())
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	id, _ := role.FromContext(ctx)
	signIn, err := a.answerer(id, s.Level)
	if err != nil {
		return nil, err
	}
	g := answer.Given{
		Customer: c, BlockerID: s.ID, Option: req.GetOption(), Text: req.GetText(), Reason: req.GetReason(),
		By:     answer.PersonAnswerer(id, signIn.Issuer, signIn.Subject),
		SignIn: answer.SignIn{Method: signInMethods[signIn.Method], At: signIn.At},
	}
	if ttl := req.GetTtl(); ttl != nil {
		if err := ttl.CheckValid(); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "ttl: %v", err)
		}
		g.TTL = ttl.AsDuration()
	}
	got, err := a.backend.Blockers.Answer(ctx, g)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return answerMsg(answer.Recorded{Answer: got, Reason: g.Reason}), nil
}

// answerer checks that id may answer a blocker of level l, and returns how
// they signed in.
func (a *adminService) answerer(id role.Identity, l blocker.Level) (role.SignIn, error) {
	if !role.MayAnswer(id, role.Level(l)) {
		return role.SignIn{}, status.Errorf(codes.PermissionDenied, "you may not answer a blocker of level %s", l)
	}
	signIn, ok := id.SignIn()
	if !ok || signIn.At.IsZero() || signInMethods[signIn.Method] == 0 {
		return role.SignIn{}, status.Error(codes.Unauthenticated,
			"answering needs the time you signed in, which your sign-in does not give; sign in again")
	}
	fresh := cmp.Or(a.backend.FreshSignIn, DefaultFreshSignIn)
	if !role.FreshFor(id, role.Level(l), a.now(), fresh) {
		return role.SignIn{}, status.Error(codes.Unauthenticated, fmt.Sprintf(
			"answering a blocker of level %s needs a sign-in within the last %v; sign in again", l, fresh))
	}
	return signIn, nil
}

// ListAnswers lists a page of the answers to a customer's blockers, in the
// order they were given.
func (a *adminService) ListAnswers(ctx context.Context, req *adminv1.ListAnswersRequest) (*adminv1.ListAnswersResponse, error) {
	c, err := a.blockersOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	all, err := a.backend.Blockers.Blockers(ctx, c)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	all = slices.DeleteFunc(all, func(s blocker.Status) bool { return s.AnswerSeq == 0 })
	slices.SortFunc(all, func(x, y blocker.Status) int { return cmp.Compare(x.AnswerSeq, y.AnswerSeq) })
	answered, next, err := page(all, req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &adminv1.ListAnswersResponse{NextPageToken: next}
	for _, s := range answered {
		rec, err := a.backend.Blockers.Recorded(ctx, c, s.ID)
		if err != nil {
			return nil, statusOf(ctx, a.log, err)
		}
		out.Answers = append(out.Answers, answerMsg(rec))
	}
	return out, nil
}
