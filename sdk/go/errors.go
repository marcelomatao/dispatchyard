package dispatchyard

import "errors"

// Errors of the client. A refused answer is a *verify.Error instead.
var (
	// ErrConnectionLost is returned by a call that is not safe to make twice
	// (register, raise_blocker, answer) when the connection dropped before
	// its result came: the broker may or may not have acted on it. The
	// client reconnects for the next call.
	ErrConnectionLost = errors.New("dispatchyard: the connection dropped before the result came; " +
		"the broker may or may not have acted on the call")
	// ErrClosed is returned by calls on a closed client.
	ErrClosed = errors.New("dispatchyard: the client is closed")
	// ErrBlockerExpired is returned by WaitForAnswer when the blocker's
	// deadline passed with no answer.
	ErrBlockerExpired = errors.New("dispatchyard: the blocker's deadline passed with no answer")
	// ErrProtocol is returned for a result that is not what the tool's
	// schema says.
	ErrProtocol = errors.New("dispatchyard: the broker's result is not in its schema's form")
)

// ToolError is the broker's refusal of a tool call: it was reached and said
// no, and calling again the same way will not help.
type ToolError struct {
	Tool    string
	Message string
}

func (e *ToolError) Error() string { return "dispatchyard: " + e.Tool + ": " + e.Message }
