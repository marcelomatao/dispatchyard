package dispatchyard

import (
	"context"
	"time"
)

// RegisterInput starts an agent session. Label is a short name people see
// on the board; it may be empty.
type RegisterInput struct {
	Label string `json:"label,omitempty"`
}

// Session is an agent's session with the broker.
type Session struct {
	ID string `json:"session_id"`
	// HeartbeatSeconds is how often to call Heartbeat.
	HeartbeatSeconds int `json:"heartbeat_seconds"`
	// StaleAt is when the session is marked stale unless a heartbeat comes.
	StaleAt time.Time `json:"stale_at"`
}

// Register starts a session. It is not made again after a dropped
// connection, which returns ErrConnectionLost: calling again starts another
// session.
func (c *Client) Register(ctx context.Context, in RegisterInput) (Session, error) {
	var out Session
	_, err := c.call(ctx, "register", in, nil, false, &out)
	return out, err
}

// HeartbeatInput tells the broker a session is alive. Doing, which may be
// empty, says what the agent is doing, in a few words.
type HeartbeatInput struct {
	SessionID string `json:"session_id"`
	Doing     string `json:"doing,omitempty"`
}

// HeartbeatResult is the session after a heartbeat.
type HeartbeatResult struct {
	SessionID string    `json:"session_id"`
	StaleAt   time.Time `json:"stale_at"`
}

// Heartbeat tells the broker the session is alive. It is made again after
// a dropped connection.
func (c *Client) Heartbeat(ctx context.Context, in HeartbeatInput) (HeartbeatResult, error) {
	var out HeartbeatResult
	_, err := c.call(ctx, "heartbeat", in, nil, true, &out)
	return out, err
}

// AnswerInput is a manager agent's answer to a blocker, within the level
// and scope an admin delegated to it: an option, a text or both, and the
// reason for the record.
type AnswerInput struct {
	BlockerID string `json:"blocker_id"`
	Option    string `json:"option,omitempty"`
	Text      string `json:"text,omitempty"`
	Reason    string `json:"reason"`
}

// AnswerResult is the broker's decision on an answer.
type AnswerResult struct {
	BlockerID string `json:"blocker_id"`
	Accepted  bool   `json:"accepted"`
}

// Answer answers a blocker as a manager agent. It is not made again after
// a dropped connection, which returns ErrConnectionLost.
func (c *Client) Answer(ctx context.Context, in AnswerInput) (AnswerResult, error) {
	var out AnswerResult
	_, err := c.call(ctx, "answer", in, nil, false, &out)
	return out, err
}
