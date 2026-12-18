package mcptransport

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
)

// registerIn and registerOut are register's arguments and result, as
// register.input.json and register.output.json describe them.
type registerIn struct {
	Label string `json:"label,omitempty"`
}

type registerOut struct {
	SessionID        string `json:"session_id"`
	HeartbeatSeconds int64  `json:"heartbeat_seconds"`
	StaleAt          string `json:"stale_at"`
}

// heartbeatIn and heartbeatOut are heartbeat's, as heartbeat.input.json
// and heartbeat.output.json describe them.
type heartbeatIn struct {
	SessionID string `json:"session_id"`
	Doing     string `json:"doing,omitempty"`
}

type heartbeatOut struct {
	SessionID string `json:"session_id"`
	StaleAt   string `json:"stale_at"`
}

// register starts a session for the calling agent.
func (ts *tools) register() mcp.ToolHandlerFor[registerIn, registerOut] {
	if ts.sessions == nil {
		return refuseAll[registerIn, registerOut](noLog("register"))
	}
	return asCaller(func(ctx context.Context, c Caller, in registerIn) (registerOut, error) {
		s, err := ts.sessions.Register(ctx, sessionAgent(c), in.Label)
		switch {
		case errors.Is(err, agentsession.ErrInvalid):
			return registerOut{}, err
		case err != nil:
			return registerOut{}, ts.failed(ctx, "register", err)
		}
		return registerOut{
			SessionID:        s.ID,
			HeartbeatSeconds: int64(s.HeartbeatEvery.Seconds()),
			StaleAt:          timestamp(s.StaleAt),
		}, nil
	})
}

// heartbeat keeps one of the calling agent's sessions alive.
func (ts *tools) heartbeat() mcp.ToolHandlerFor[heartbeatIn, heartbeatOut] {
	if ts.sessions == nil {
		return refuseAll[heartbeatIn, heartbeatOut](noLog("heartbeat"))
	}
	return asCaller(func(ctx context.Context, c Caller, in heartbeatIn) (heartbeatOut, error) {
		s, err := ts.sessions.Heartbeat(ctx, sessionAgent(c), in.SessionID, in.Doing)
		switch {
		case errors.Is(err, agentsession.ErrNoSession):
			// The id matched the schema's pattern, so it is safe to echo.
			return heartbeatOut{}, fmt.Errorf("no session %s of this agent: call register to start one", in.SessionID)
		case errors.Is(err, agentsession.ErrInvalid):
			return heartbeatOut{}, err
		case err != nil:
			return heartbeatOut{}, ts.failed(ctx, "heartbeat", err)
		}
		return heartbeatOut{SessionID: s.ID, StaleAt: timestamp(s.StaleAt)}, nil
	})
}
