package mcptransport

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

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

// AgentToken is the access token an agent called with over HTTPS, as the
// guard checked it: the authorization server that issued it, the OAuth
// client it was issued to and when (zero when the token said not). A
// manager agent's answer is signed with them. It is kept apart from Caller,
// which names the agent the same way whatever token it holds.
type AgentToken struct {
	Issuer   string    `json:"issuer"`
	ClientID string    `json:"client_id"`
	IssuedAt time.Time `json:"issued_at"`
}

// Local mode has one customer and no registry of agents: every process of
// the owner's account that reaches the socket is the owner's agent. So on
// the socket every caller is LocalAgent of the install's customer, which is
// LocalCustomer unless its owner named it otherwise, with the owner's
// user id as its Owner ("uid=1000", as the admin socket names the owner),
// and its sessions tell one agent process from another.
const (
	LocalCustomer = eventlog.CustomerID("local")
	LocalAgent    = "local"
)

// localCaller is the caller on the local socket of the account uid, in
// customer c, LocalCustomer when empty.
func localCaller(c eventlog.CustomerID, uid uint32) Caller {
	return Caller{Customer: cmp.Or(c, LocalCustomer), Agent: LocalAgent, Owner: "uid=" + strconv.FormatUint(uint64(uid), 10)}
}

// agentCaller is the caller over HTTPS: the registered agent whose token
// the guard checked.
func agentCaller(id agent.Identity) Caller {
	return Caller{Customer: eventlog.CustomerID(id.Customer), Agent: id.Agent, Owner: id.Owner}
}

// agentCall is the caller over HTTPS and the token it called with.
func agentCall(id agent.Identity) (Caller, *AgentToken, bool) {
	return agentCaller(id), &AgentToken{Issuer: id.Issuer, ClientID: id.ClientID, IssuedAt: id.IssuedAt}, true
}

// httpsCall is the caller of a request the guard let through, and its token.
func httpsCall(r *http.Request) (Caller, *AgentToken, bool) {
	id, ok := agent.FromContext(r.Context())
	if !ok {
		return Caller{}, nil, false
	}
	return agentCall(id)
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

// checkedCall is what callerHeader carries: the caller and, over HTTPS,
// its token.
type checkedCall struct {
	Caller
	Token *AgentToken `json:"token,omitempty"`
}

// withCaller returns next with the caller callerOf finds for each request
// in callerHeader, with no token, and no callerHeader when it finds none.
func withCaller(next http.Handler, callerOf func(*http.Request) (Caller, bool)) http.Handler {
	return withCheckedCall(next, func(r *http.Request) (Caller, *AgentToken, bool) {
		c, ok := callerOf(r)
		return c, nil, ok
	})
}

// withCheckedCall is withCaller for a transport that checks a token too:
// checkedOf returns the caller, its token or nil, and whether it found one.
func withCheckedCall(next http.Handler, checkedOf func(*http.Request) (Caller, *AgentToken, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		r.Header.Del(callerHeader)
		if c, tok, ok := checkedOf(r); ok {
			b, err := json.Marshal(checkedCall{Caller: c, Token: tok})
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
	c, ok := checkedOf(req)
	return c.Caller, ok
}

// TokenOf returns the agent token a tool call came with over HTTPS, as the
// guard checked it, or nil for a call with none, such as one over the local
// socket.
func TokenOf(req *mcp.CallToolRequest) *AgentToken {
	c, ok := checkedOf(req)
	if !ok {
		return nil
	}
	return c.Token
}

// checkedOf decodes the checked call in req's callerHeader.
func checkedOf(req *mcp.CallToolRequest) (checkedCall, bool) {
	if req == nil || req.Extra == nil {
		return checkedCall{}, false
	}
	values := req.Extra.Header.Values(callerHeader)
	if len(values) != 1 {
		return checkedCall{}, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(values[0])))
	dec.DisallowUnknownFields()
	var c checkedCall
	if err := dec.Decode(&c); err != nil || c.Customer == "" || c.Agent == "" {
		return checkedCall{}, false
	}
	return c, true
}
