package mcptransport

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// The wait_for_answer tool, as version 2 of its schema allows it to work.
//
// A call is a bounded long poll: it returns the blocker's answer as soon
// as it is recorded, and otherwise returns state "pending" after the
// shorter of timeout_seconds and the broker's bound (AnswerWait, 25
// seconds by default, under the 30 seconds after which proxies and clients
// commonly give up on a quiet request), and the agent calls again. A
// blocker has one answer at a time, and every call reads it back from the
// one event that records it, so delivery is idempotent until a person
// reverses the answer, and again after: an agent whose connection
// dropped at any point, or that lost a result, calls again, on a new
// connection or session too, and gets the same signed answer, byte for
// byte. Nothing is kept per connection, so nothing is lost with one.
//
// The SDK does not end a call whose HTTP connection dropped: the call
// runs on, holding one of the agent's open calls, until its wait runs out.
// So a new call of the agent's for a blocker ends any earlier one for it
// that is still open, and starts once that one has ended.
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
		ctx, end, err := ts.latest.start(ctx, waitKey{c, in.BlockerID})
		if err != nil {
			return waitForAnswerOut{}, err
		}
		defer end()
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
		case errors.Is(err, sealing.ErrRecordRemoved):
			return waitForAnswerOut{}, textRemoved(in.BlockerID, "stop waiting for it, and raise a new "+
				"blocker if you still need an answer")
		case errors.Is(err, sealing.ErrKeyDestroyed): // with every other text of the customer
			return waitForAnswerOut{}, textRemoved(in.BlockerID, "stop waiting for it")
		case err != nil && ctx.Err() != nil:
			return waitForAnswerOut{}, context.Cause(ctx)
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

// textRemoved says that nobody can read blocker id any more, nor its answer,
// and what the agent does now.
func textRemoved(id, now string) error {
	return fmt.Errorf("the text of blocker %s was removed for good: %s", id, now)
}

// errSuperseded ends a wait_for_answer call when the same agent calls again
// for the same blocker.
var errSuperseded = errors.New("wait_for_answer: a newer wait_for_answer call of this agent for this " +
	"blocker took over from this one")

// waitKey names the open wait_for_answer call of one agent for one blocker.
type waitKey struct {
	caller  Caller
	blocker string
}

// openWait is a wait_for_answer call that is open: cancel ends it, and
// ended is closed once it has.
type openWait struct {
	cancel context.CancelCauseFunc
	ended  chan struct{}
}

// latestWaits keeps the latest wait_for_answer call of each agent for each
// blocker, and ends the earlier ones.
type latestWaits struct {
	mu   sync.Mutex
	open map[waitKey]*openWait
}

func newLatestWaits() *latestWaits { return &latestWaits{open: make(map[waitKey]*openWait)} }

// start ends the open call for k, if any, waits until it has ended, and
// records a new one, which ends with ctx or a newer call. It returns the
// new call's context and the function to call when it ends.
func (l *latestWaits) start(ctx context.Context, k waitKey) (context.Context, func(), error) {
	ctx, cancel := context.WithCancelCause(ctx)
	w := &openWait{cancel: cancel, ended: make(chan struct{})}
	l.mu.Lock()
	old := l.open[k]
	l.open[k] = w
	l.mu.Unlock()
	if old != nil {
		old.cancel(errSuperseded)
		select {
		case <-old.ended:
		case <-ctx.Done():
		}
	}
	end := func() {
		l.mu.Lock()
		if l.open[k] == w {
			delete(l.open, k)
		}
		l.mu.Unlock()
		cancel(context.Canceled)
		close(w.ended)
	}
	if err := ctx.Err(); err != nil {
		end()
		return nil, nil, context.Cause(ctx)
	}
	return ctx, end, nil
}
