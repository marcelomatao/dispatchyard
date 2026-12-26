package mcptransport

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// raiseBlockerOut is raise_blocker's result, as raise_blocker.output.json
// describes it. Its arguments are blocker.Input, as version 3 of
// raise_blocker.input.json describes them.
type raiseBlockerOut struct {
	BlockerID string `json:"blocker_id"`
}

var errNoKeys = errors.New("raise_blocker is not available in this broker: it is not set up with keys " +
	"to seal blockers with")

// raiseBlocker records a blocker the calling agent raises in one of its
// live sessions, once it passes the checks before anyone sees it. A repeat
// of an open blocker of the agent gets that blocker's id.
func (ts *tools) raiseBlocker() mcp.ToolHandlerFor[blocker.Input, raiseBlockerOut] {
	switch {
	case ts.sessions == nil:
		return refuseAll[blocker.Input, raiseBlockerOut](noLog("raise_blocker"))
	case ts.blockers == nil:
		return refuseAll[blocker.Input, raiseBlockerOut](errNoKeys)
	}
	return asCaller(func(ctx context.Context, c Caller, in blocker.Input) (raiseBlockerOut, error) {
		r, err := ts.blockers.Raise(ctx, blocker.Caller{Agent: c.Agent, Customer: c.Customer}, in)
		switch {
		case errors.Is(err, blocker.ErrNoSession):
			// The id matched the schema's pattern, so it is safe to echo.
			return raiseBlockerOut{}, fmt.Errorf("no session %s of this agent: call register to start one", in.SessionID)
		case errors.Is(err, blocker.ErrStaleSession):
			return raiseBlockerOut{}, fmt.Errorf("session %s is stale: call heartbeat to bring it back, "+
				"then raise the blocker again", in.SessionID)
		case errors.Is(err, blocker.ErrInvalid), errors.Is(err, blocker.ErrStaleEvidence):
			// Their messages name fields and rules, never the blocker's text.
			return raiseBlockerOut{}, err
		case err != nil:
			return raiseBlockerOut{}, ts.failed(ctx, "raise_blocker", err)
		}
		return raiseBlockerOut{BlockerID: r.ID}, nil
	})
}
