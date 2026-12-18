// Package dispatchyard is the Go SDK agents use to talk to a Dispatchyard
// broker over MCP: register a session, heartbeat, raise a blocker, wait for
// its answer, answer as a manager agent, and subscribe to events.
//
// It reaches the broker over stdio (a command such as `dispatchyard mcp`),
// the broker's local socket, or HTTPS with a bearer token, and reconnects
// with backoff when the connection drops: a wait for an answer is asked
// again, and a subscription resumes after the last event it delivered.
//
// No answer reaches the agent unchecked. Before WaitForAnswer returns an
// answer, the SDK checks it with package verify, its own implementation of
// the broker's answer format: the signature by a broker key the agent pins,
// the binding to the blocker the agent raised and the content it raised,
// the expiry, and who may answer the blocker's level. A forged, moved,
// changed, expired or too-low answer is refused with a *verify.Error.
//
// The import path ends in "go", so import the package with a name:
//
//	import dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
package dispatchyard
