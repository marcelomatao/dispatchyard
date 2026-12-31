package mcptransport

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

// seenCaller serves a request through withCaller and returns the caller a
// tool call on it would see.
func seenCaller(t *testing.T, forged string, callerOf func(*http.Request) (Caller, bool)) (Caller, bool) {
	t.Helper()
	var got Caller
	var ok bool
	h := withCaller(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, ok = CallerOf(&mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: r.Header}})
	}), callerOf)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/mcp", nil)
	if forged != "" {
		req.Header.Set(callerHeader, forged)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got, ok
}

// The caller a tool sees is the one the transport checked, never one the
// client wrote into the request itself.
func TestToolsSeeTheCheckedCallerOnly(t *testing.T) {
	forged := `{"customer":"globex","agent":"admin-bot","owner":"mallory"}`
	checked := Caller{Customer: "acme", Agent: "build-bot", Owner: "ops"}

	got, ok := seenCaller(t, forged, func(*http.Request) (Caller, bool) { return checked, true })
	if !ok || got != checked {
		t.Errorf("caller %+v, %v; want the checked %+v", got, ok, checked)
	}
	if got, ok := seenCaller(t, forged, func(*http.Request) (Caller, bool) { return Caller{}, false }); ok {
		t.Errorf("with no checked caller, the tool saw the forged %+v", got)
	}
}

// A call with no request behind it, as over an in-memory transport, or
// with a caller that does not decode, has no caller.
func TestCallerOfWithoutACheckedCaller(t *testing.T) {
	tests := map[string]*mcp.CallToolRequest{
		"no extra":       {},
		"no header":      {Extra: &mcp.RequestExtra{}},
		"not JSON":       {Extra: &mcp.RequestExtra{Header: http.Header{callerHeader: {"{"}}}},
		"no customer":    {Extra: &mcp.RequestExtra{Header: http.Header{callerHeader: {`{"agent":"a"}`}}}},
		"two of them":    {Extra: &mcp.RequestExtra{Header: http.Header{callerHeader: {`{"customer":"a","agent":"a"}`, `{"customer":"b","agent":"b"}`}}}},
		"unknown fields": {Extra: &mcp.RequestExtra{Header: http.Header{callerHeader: {`{"customer":"a","agent":"a","admin":true}`}}}},
	}
	for name, req := range tests {
		t.Run(name, func(t *testing.T) {
			if got, ok := CallerOf(req); ok {
				t.Errorf("caller %+v", got)
			}
		})
	}
}

// Who calls on each transport: on the local socket, the owner's agents,
// all in the local customer; over HTTPS, the registered agent the guard
// checked.
func TestCallersOfEachTransport(t *testing.T) {
	if got, want := localCaller("shop", 1000), (Caller{Customer: "shop", Agent: LocalAgent, Owner: "uid=1000"}); got != want {
		t.Errorf("localCaller of a named customer = %+v, want %+v", got, want)
	}
	if got, want := localCaller("", 1000), (Caller{Customer: LocalCustomer, Agent: LocalAgent, Owner: "uid=1000"}); got != want {
		t.Errorf("local caller %+v, want %+v", got, want)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://dy.example.test/mcp", nil)
	if _, _, ok := httpsCall(req); ok {
		t.Error("a request the guard did not pass has a caller")
	}
	id := agent.Identity{Agent: "build-bot", Owner: "ops", Customer: "acme", Subject: "sub", Issuer: "https://as.example.test"}
	if got, want := agentCaller(id), (Caller{Customer: "acme", Agent: "build-bot", Owner: "ops"}); got != want {
		t.Errorf("HTTPS caller %+v, want %+v", got, want)
	}
}

// Over HTTPS a tool also sees the agent token the guard checked: its
// issuer, client id and issue time, which a manager agent's answer is
// signed with. On the socket, and with a forged header, there is none.
func TestToolsSeeTheCheckedAgentToken(t *testing.T) {
	issued := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	id := agent.Identity{Agent: "build-bot", Owner: "ops", Customer: "acme", Subject: "sub",
		Issuer: "https://as.example.test", ClientID: "build-client", IssuedAt: issued}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://dy.example.test/mcp", nil)
	c, tok, ok := agentCall(id)
	if !ok || c != (Caller{Customer: "acme", Agent: "build-bot", Owner: "ops"}) || tok == nil ||
		*tok != (AgentToken{Issuer: "https://as.example.test", ClientID: "build-client", IssuedAt: issued}) {
		t.Fatalf("agentCall = %+v, %+v, %v", c, tok, ok)
	}
	if _, _, ok := httpsCall(req); ok {
		t.Error("a request the guard did not pass has a caller")
	}

	var got *AgentToken
	h := withCheckedCall(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = TokenOf(&mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: r.Header}})
	}), func(*http.Request) (Caller, *AgentToken, bool) { return c, tok, true })
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got == nil || !got.IssuedAt.Equal(issued) || got.Issuer != tok.Issuer || got.ClientID != tok.ClientID {
		t.Errorf("the tool saw token %+v, want %+v", got, tok)
	}

	forged := `{"customer":"acme","agent":"build-bot","owner":"ops","token":{"issuer":"x","client_id":"y","issued_at":"2026-12-18T09:00:00Z"}}`
	got = nil
	seen := func(callerOf func(*http.Request) (Caller, bool)) {
		h := withCaller(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = TokenOf(&mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: r.Header}})
		}), callerOf)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/mcp", nil)
		r.Header.Set(callerHeader, forged)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	seen(func(*http.Request) (Caller, bool) { return localCaller("", 1000), true })
	if got != nil {
		t.Errorf("a socket caller has token %+v", got)
	}
	seen(func(*http.Request) (Caller, bool) { return Caller{}, false })
	if got != nil {
		t.Errorf("an unchecked call has the forged token %+v", got)
	}
	if TokenOf(nil) != nil {
		t.Error("a call with no request has a token")
	}
}
