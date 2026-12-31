package grpctransport

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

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
	by, signIn, err := a.answerer(id, s.Level)
	if err != nil {
		return nil, err
	}
	g := answer.Given{
		Customer: c, BlockerID: s.ID, Option: req.GetOption(), Text: req.GetText(), Reason: req.GetReason(),
		By: by, SignIn: signIn,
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

// answerer checks, as answer.ForPerson does for every way a person
// answers, that id may answer a blocker of level l, and returns who answers
// and how they signed in.
func (a *adminService) answerer(id role.Identity, l blocker.Level) (answer.Answerer, answer.SignIn, error) {
	by, signIn, err := answer.ForPerson(id, l, a.now(), cmp.Or(a.backend.FreshSignIn, DefaultFreshSignIn))
	switch {
	case errors.Is(err, answer.ErrNotAllowed):
		return by, signIn, status.Errorf(codes.PermissionDenied, "you may not answer a blocker of level %s", l)
	case errors.Is(err, answer.ErrSignInNeeded):
		return by, signIn, status.Error(codes.Unauthenticated, err.Error()+"; sign in again")
	}
	return by, signIn, err
}

// ListAnswers lists a page of the answers to a customer's blockers, in the
// order they were given. One whose text was removed has its blocker's id and
// level alone.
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
		if errors.Is(err, sealing.ErrKeyDestroyed) { // its text was removed
			out.Answers = append(out.Answers, &adminv1.Answer{BlockerId: s.ID, Level: adminv1.Level(s.Level)})
			continue
		}
		if err != nil {
			return nil, statusOf(ctx, a.log, err)
		}
		out.Answers = append(out.Answers, answerMsg(rec))
	}
	return out, nil
}
