package mcptransport

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// The answer tool: a manager agent answers another agent's blocker, within
// a delegation an admin recorded for it.
//
// Only an agent that called over HTTPS with its agent token may answer:
// the token names it in the registry (agents_file) by its issuer and client
// id, which give its registered name, the name delegations use, and its
// customer. On the local socket every caller is the owner's one local
// agent, which no admin can delegate to, so the tool refuses there; the
// owner answers as a person.
//
// The broker decides from the blocker as it recorded it, within the one
// decision that records the answer (answer.Given.Authorize): a delegation
// of the caller's, in force, must cover the blocker's agent and level
// (delegation.MayAgentAnswer). The answer is signed with the manager agent
// as answerer, at the delegation's level, and the token's issuer, client id
// and issue time, and recorded through the one answer service, so the
// agent that raised the blocker gets it from wait_for_answer.

// answerIn and answerOut are answer's arguments and result, as
// answer.input.json and answer.output.json describe them.
type answerIn struct {
	BlockerID string `json:"blocker_id"`
	Option    string `json:"option,omitempty"`
	Text      string `json:"text,omitempty"`
	Reason    string `json:"reason"`
}

type answerOut struct {
	BlockerID string `json:"blocker_id"`
	Accepted  bool   `json:"accepted"`
}

var (
	errNoAnswerSigner = errors.New("answer is not available in this broker: it has no key to sign answers with")
	errNotManager     = errors.New("answer is for manager agents, which call over HTTPS with their agent " +
		"token and an admin's delegation: on the local socket there is no manager agent, and the " +
		"owner answers blockers as a person")
	errNoIssueTime = errors.New("the agent token has no iat claim: the broker signs a manager agent's " +
		"answer with the time its token was issued, so its authorization server must send iat")
)

// notCovered is Authorize's refusal of a blocker no delegation lets the
// caller answer.
type notCovered struct{ why string }

func (e notCovered) Error() string { return e.why }

// delegationsFailed is Authorize's error when the delegations could not be
// read: the broker's failure, not the caller's.
type delegationsFailed struct{ err error }

func (e delegationsFailed) Error() string { return "read the delegations: " + e.err.Error() }
func (e delegationsFailed) Unwrap() error { return e.err }

// answer records a manager agent's answer to a blocker of its customer.
func (ts *tools) answer() mcp.ToolHandlerFor[answerIn, answerOut] {
	switch {
	case ts.sessions == nil:
		return refuseAll[answerIn, answerOut](noLog("answer"))
	case ts.answers == nil:
		return refuseAll[answerIn, answerOut](errors.New("answer is not available in this broker: " +
			"it is not set up with keys to open blockers with"))
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in answerIn) (*mcp.CallToolResult, answerOut, error) {
		c, ok := CallerOf(req)
		if !ok {
			return nil, answerOut{}, errNoCaller
		}
		tok := TokenOf(req)
		switch {
		case tok == nil:
			return nil, answerOut{}, errNotManager
		case tok.IssuedAt.IsZero():
			return nil, answerOut{}, errNoIssueTime
		}
		manager := delegation.Agent{Customer: c.Customer, Name: c.Agent}
		_, err := ts.answers.Answer(ctx, answer.Given{
			Customer: c.Customer, BlockerID: in.BlockerID, Option: in.Option, Text: in.Text, Reason: in.Reason,
			SignIn: answer.SignIn{Method: answer.AgentToken, At: tok.IssuedAt},
			Authorize: func(ctx context.Context, b blocker.Blocker) (answer.Answerer, error) {
				d, ok, err := ts.delegations.MayAnswer(ctx, manager, b)
				switch {
				case err != nil:
					return answer.Answerer{}, delegationsFailed{err}
				case !ok:
					return answer.Answerer{}, whyNotCovered(manager, b)
				}
				return d.Answerer(tok.Issuer, tok.ClientID), nil
			},
		})
		var refused notCovered
		var failed delegationsFailed
		switch {
		case err == nil:
			return nil, answerOut{BlockerID: in.BlockerID, Accepted: true}, nil
		case errors.Is(err, answer.ErrNoSigner):
			return nil, answerOut{}, errNoAnswerSigner
		case errors.Is(err, answer.ErrNoBlocker):
			// The id matched the schema's pattern, so it is safe to echo.
			// Another customer's blocker is not in this customer's log, so
			// it is refused just as one never raised.
			return nil, answerOut{}, fmt.Errorf("no blocker %s of this agent's customer", in.BlockerID)
		case errors.Is(err, sealing.ErrKeyDestroyed):
			return nil, answerOut{}, textRemoved(in.BlockerID, "it takes no answer")
		case errors.As(err, &refused):
			return nil, answerOut{}, refused
		case errors.Is(err, answer.ErrAnswered):
			return nil, answerOut{}, fmt.Errorf("blocker %s has its answer already: a blocker gets one", in.BlockerID)
		case errors.Is(err, answer.ErrPastDeadline), errors.Is(err, answer.ErrInvalid),
			errors.Is(err, answer.ErrNotAllowed):
			// Their messages name fields, rules and times, never the text.
			return nil, answerOut{}, err
		case errors.As(err, &failed), ctx.Err() == nil:
			return nil, answerOut{}, ts.failed(ctx, "answer", err)
		}
		return nil, answerOut{}, context.Cause(ctx)
	}
}

// whyNotCovered says why no delegation lets manager answer b.
func whyNotCovered(manager delegation.Agent, b blocker.Blocker) notCovered {
	switch {
	case b.Agent == manager.Name:
		return notCovered{"a manager agent never answers its own blockers"}
	case !answer.KindMayAnswer(answer.ManagerAgent, b.Level):
		return notCovered{fmt.Sprintf("blocker %s is at level %s, which only a person may answer", b.ID, b.Level)}
	}
	return notCovered{fmt.Sprintf("no delegation in force lets this agent answer blocker %s: an admin "+
		"must delegate level %s for the agent that raised it", b.ID, b.Level)}
}
