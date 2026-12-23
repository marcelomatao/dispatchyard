package mcptransport

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// tools holds the built tools' handlers and the domain they work on. Each
// acts for its caller (see asCaller), within the caller's customer only.
type tools struct {
	// sessions is nil when the broker runs without an event log, and
	// blockers too, or when it has no keys.
	sessions *agentsession.Service
	leases   *lease.Service
	blockers *blocker.Service
	log      *slog.Logger

	// subs is nil when the broker runs without an event log.
	subs *subscriber

	// answers is nil when blockers is; waits bounds each agent's open
	// wait_for_answer calls, each waiting up to answerWait, and latest
	// keeps one per agent and blocker.
	answers *answer.Service
	// delegations, set with answers, decides which blockers a manager
	// agent may answer.
	delegations *delegation.Service
	waits       *openCalls
	latest      *latestWaits
	answerWait  time.Duration
}

func newToolSet(opts ServerOptions) *tools {
	ts := &tools{log: opts.Logger, waits: newOpenCalls(maxOpenWaits),
		latest: newLatestWaits(), answerWait: opts.AnswerWait}
	if ts.log == nil {
		ts.log = slog.New(slog.DiscardHandler)
	}
	if opts.Log != nil {
		ts.sessions = agentsession.New(opts.Log, agentsession.Options{
			Clock: opts.Clock, HeartbeatEvery: opts.HeartbeatEvery, MissedBeats: opts.MissedBeats,
		})
		ts.leases = lease.NewService(opts.Log, lease.Options{Clock: opts.Clock, Policy: opts.LeasePolicy})
		if opts.Keys != nil {
			ts.blockers = blocker.NewService(opts.Log, opts.Keys, blocker.Options{Clock: opts.Clock, Raised: opts.Raised})
			ts.answers = answer.NewService(opts.Log, opts.Keys, opts.Signer, answer.ServiceOptions{Clock: opts.Clock})
			ts.delegations = delegation.NewService(opts.Log, delegation.Options{Clock: opts.Clock})
		}
	}
	if opts.Log != nil {
		ts.subs = newSubscriber(opts.Log, subscribeLimitsOf(opts))
	}
	return ts
}

// add adds tool to s with its handler, and reports false for a tool whose
// behaviour is not built yet.
func (ts *tools) add(s *mcp.Server, tool *mcp.Tool) bool {
	switch tool.Name {
	case "register":
		mcp.AddTool(s, tool, ts.register())
	case "heartbeat":
		mcp.AddTool(s, tool, ts.heartbeat())
	case "raise_blocker":
		mcp.AddTool(s, tool, ts.raiseBlocker())
	case "subscribe":
		mcp.AddTool(s, tool, ts.subscribe())
	case "wait_for_answer":
		mcp.AddTool(s, tool, ts.waitForAnswer())
	case "answer":
		mcp.AddTool(s, tool, ts.answer())
	case "request_lease":
		mcp.AddTool(s, tool, ts.requestLease())
	case "release":
		mcp.AddTool(s, tool, ts.release())
	default:
		return false
	}
	return true
}

var errNoCaller = errors.New("the broker cannot tell who is calling: call it over its MCP socket " +
	"or over HTTPS with an agent token")

// asCaller returns the handler of a tool that acts for its caller: it refuses
// a call no transport vouched for, and otherwise calls fn with the caller.
func asCaller[In, Out any](fn func(ctx context.Context, c Caller, in In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		c, ok := CallerOf(req)
		if !ok {
			var zero Out
			return nil, zero, errNoCaller
		}
		out, err := fn(ctx, c, in)
		return nil, out, err
	}
}

// refuseAll returns the handler of a tool that answers every call with err.
func refuseAll[In, Out any](err error) mcp.ToolHandlerFor[In, Out] {
	return func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		return nil, zero, err
	}
}

// failed is the error a tool returns when the broker failed, not the
// caller: it is logged in full and the agent is told only to try again.
func (ts *tools) failed(ctx context.Context, tool string, err error) error {
	ts.log.WarnContext(ctx, "mcp: a tool call failed", "tool", tool, "err", err)
	return errors.New(tool + ": the broker could not record it; try again")
}

// noLog is the error of a tool that needs the event log on a broker that
// runs without one.
func noLog(tool string) error {
	return errors.New(tool + " is not available yet in this broker (schema " + mcpv1.Version +
		"): it runs without an event log to record it in")
}

// sessionAgent is the caller as the owner of agent sessions.
func sessionAgent(c Caller) agentsession.Agent {
	return agentsession.Agent{Customer: c.Customer, Name: c.Agent, Owner: c.Owner}
}

// timestamp is t as the schemas' date-time: RFC 3339 in UTC.
func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
