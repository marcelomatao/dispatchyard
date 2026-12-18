//go:build integration

package dispatchyard

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// HTTPS reaches the broker over TLS with the token source's bearer token
// on every request.
func TestIntegrationHTTPS(t *testing.T) {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return heartbeatServer("https")
	}, nil)
	var refused atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			refused.Add(1)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	tokens := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token", TokenType: "Bearer"})
	if got := heartbeatVia(t, HTTPS(srv.URL+"/mcp", tokens, srv.Client())); got != "https" {
		t.Errorf("reached %q, want the HTTPS broker", got)
	}
	if refused.Load() != 0 {
		t.Errorf("%d requests came without the token", refused.Load())
	}
}
