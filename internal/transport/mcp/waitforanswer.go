package mcptransport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
)

// The wait_for_answer tool, as version 2 of its schema allows it to work.
//
// A call is a bounded long poll: it returns the blocker's answer as soon
// as it is recorded, and otherwise returns state "pending" after the
// shorter of timeout_seconds and the broker's bound (AnswerWait, 25
// seconds by default, under the 30 seconds after which proxies and clients
// commonly give up on a quiet request), and the agent calls again. A
// blocker has one answer, recorded once, and every call reads it back from
// that one event, so delivery is idempotent: an agent whose connection
// dropped at any point, or that lost a result, calls again, on a new
// connection or session too, and gets the same signed answer, byte for
// byte. Nothing is kept per connection, so nothing is lost with one.
//
// With output_version "v2" the output adds the blocker as the broker
// recorded it, which the agent needs to verify the answer (see
// internal/blocker/answer/SPEC.md); without it the output is version 1's.

// defaultAnswerWait bounds one wait_for_answer call on a broker whose
// ServerOptions.AnswerWait is zero.
const defaultAnswerWait = 25 * time.Second

// maxOpenWaits is how many wait_for_answer calls one agent may have open
// at once: enough for an agent waiting on several blockers, not so many
// that one agent holds the broker's connections and log readers.
const maxOpenWaits = 8

type waitForAnswerIn struct {
	BlockerID      string `json:"blocker_id"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	OutputVersion  string `json:"output_version,omitempty"`
}

// waitForAnswerOut is wait_for_answer's result, as the output schemas
// describe it: Blocker is set only for output version 2.
type waitForAnswerOut struct {
	BlockerID string              `json:"blocker_id"`
	State     string              `json:"state"`
	Answer    *answer.Wire        `json:"answer,omitempty"`
	Blocker   *answer.BlockerWire `json:"blocker,omitempty"`
}

var errNoAnswerKeys = errors.New("wait_for_answer is not available in this broker: it is not set up " +
	"with keys to open blockers with")

// answerWaitFor returns how long a call asking to wait timeoutSeconds (0:
// not given) waits at most.
func (ts *tools) answerWaitFor(timeoutSeconds int) time.Duration {
	d := ts.answerWait
	if d <= 0 {
		d = defaultAnswerWait
	}
	if asked := time.Duration(timeoutSeconds) * time.Second; timeoutSeconds > 0 && asked < d {
		d = asked
	}
	return d
}

// waitForAnswer tells the agent that raised a blocker where it stands, with
// its signed answer once there is one.
func (ts *tools) waitForAnswer() mcp.ToolHandlerFor[waitForAnswerIn, waitForAnswerOut] {
	switch {
	case ts.sessions == nil:
		return refuseAll[waitForAnswerIn, waitForAnswerOut](noLog("wait_for_answer"))
	case ts.answers == nil:
		return refuseAll[waitForAnswerIn, waitForAnswerOut](errNoAnswerKeys)
	}
	return asCaller(func(ctx context.Context, c Caller, in waitForAnswerIn) (waitForAnswerOut, error) {
		release, ok := ts.waits.enter(c)
		if !ok {
			return waitForAnswerOut{}, fmt.Errorf("this agent has the most wait_for_answer calls open "+
				"that it may (%d): end one first", maxOpenWaits)
		}
		defer release()
		st, err := ts.answers.Wait(ctx, blocker.Caller{Agent: c.Agent, Customer: c.Customer},
			in.BlockerID, ts.answerWaitFor(in.TimeoutSeconds))
		switch {
		case errors.Is(err, answer.ErrNoBlocker):
			// The id matched the schema's pattern, so it is safe to echo.
			return waitForAnswerOut{}, fmt.Errorf("no blocker %s of this agent", in.BlockerID)
		case err != nil && ctx.Err() != nil:
			return waitForAnswerOut{}, ctx.Err()
		case err != nil:
			return waitForAnswerOut{}, ts.failed(ctx, "wait_for_answer", err)
		}
		out := waitForAnswerOut{BlockerID: in.BlockerID, State: st.Standing.String()}
		if st.Standing == answer.Answered {
			w := st.Answer.Wire()
			out.Answer = &w
		}
		if in.OutputVersion == "v2" {
			w := answer.BlockerWireOf(st.Blocker)
			out.Blocker = &w
		}
		return out, nil
	})
}
