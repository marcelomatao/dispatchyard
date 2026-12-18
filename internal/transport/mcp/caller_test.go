package mcptransport

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
	if got, want := localCaller(1000), (Caller{Customer: LocalCustomer, Agent: LocalAgent, Owner: "uid=1000"}); got != want {
		t.Errorf("local caller %+v, want %+v", got, want)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://dy.example.test/mcp", nil)
	if _, ok := httpsCaller(req); ok {
		t.Error("a request the guard did not pass has a caller")
	}
	id := agent.Identity{Agent: "build-bot", Owner: "ops", Customer: "acme", Subject: "sub", Issuer: "https://as.example.test"}
	if got, want := agentCaller(id), (Caller{Customer: "acme", Agent: "build-bot", Owner: "ops"}); got != want {
		t.Errorf("HTTPS caller %+v, want %+v", got, want)
	}
}
