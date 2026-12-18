package mcptransport

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

// Caller is who calls a tool, as the transport checked it before the call
// reached the MCP server. A tool handler gets it with CallerOf, and acts
// for it within its customer only.
type Caller struct {
	// Customer is the customer the caller belongs to, whose log the call
	// reads and writes.
	Customer eventlog.CustomerID `json:"customer"`
	// Agent is the registered agent's name, and Owner the person it
	// belongs to.
	Agent string `json:"agent"`
	Owner string `json:"owner"`
}

// Local mode has one customer and no registry of agents: every process of
// the owner's account that reaches the socket is the owner's agent. So on
// the socket every caller is LocalAgent of LocalCustomer, with the owner's
// user id as its Owner ("uid=1000", as the admin socket names the owner),
// and its sessions tell one agent process from another.
const (
	LocalCustomer = eventlog.CustomerID("local")
	LocalAgent    = "local"
)

// localCaller is the caller on the local socket of the account uid.
func localCaller(uid uint32) Caller {
	return Caller{Customer: LocalCustomer, Agent: LocalAgent, Owner: "uid=" + strconv.FormatUint(uint64(uid), 10)}
}

// agentCaller is the caller over HTTPS: the registered agent whose token
// the guard checked.
func agentCaller(id agent.Identity) Caller {
	return Caller{Customer: eventlog.CustomerID(id.Customer), Agent: id.Agent, Owner: id.Owner}
}

// httpsCaller is the caller of a request the guard let through.
func httpsCaller(r *http.Request) (Caller, bool) {
	id, ok := agent.FromContext(r.Context())
	if !ok {
		return Caller{}, false
	}
	return agentCaller(id), true
}

// callerHeader carries the checked caller, as JSON, from the HTTP layer to
// the tool handlers, which see each request's headers in
// mcp.RequestExtra. It is a request header only inside the broker:
// withCaller deletes whatever the client sent under that name before it
// sets its own, and every MCP handler the transports serve is wrapped by
// it (see newStreamableHandler), so a client can never choose its caller.
// Each call carries the caller of its own request, so an MCP session's id
// used with another agent's token acts as that other agent, not as the
// session's first caller.
const callerHeader = "Dispatchyard-Checked-Caller"

// withCaller returns next with the caller callerOf finds for each request
// in callerHeader, and no callerHeader when it finds none.
func withCaller(next http.Handler, callerOf func(*http.Request) (Caller, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		r.Header.Del(callerHeader)
		if c, ok := callerOf(r); ok {
			b, err := json.Marshal(c)
			if err != nil {
				// A struct of strings always marshals.
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			r.Header.Set(callerHeader, string(b))
		}
		next.ServeHTTP(w, r)
	})
}

// CallerOf returns the caller of a tool call, as the transport checked
// it. It returns false for a call with no checked caller, such as one over
// an in-memory transport; a handler must then refuse the call.
func CallerOf(req *mcp.CallToolRequest) (Caller, bool) {
	if req == nil || req.Extra == nil {
		return Caller{}, false
	}
	values := req.Extra.Header.Values(callerHeader)
	if len(values) != 1 {
		return Caller{}, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(values[0])))
	dec.DisallowUnknownFields()
	var c Caller
	if err := dec.Decode(&c); err != nil || c.Customer == "" || c.Agent == "" {
		return Caller{}, false
	}
	return c, true
}
