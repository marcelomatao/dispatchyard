package agent

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMetadataPath(t *testing.T) {
	tests := []struct {
		resource, wantPath, wantURL string
	}{
		{"https://b.example.test/mcp", "/.well-known/oauth-protected-resource/mcp",
			"https://b.example.test/.well-known/oauth-protected-resource/mcp"},
		{"https://b.example.test", "/.well-known/oauth-protected-resource",
			"https://b.example.test/.well-known/oauth-protected-resource"},
		{"https://b.example.test:8443/a/mcp", "/.well-known/oauth-protected-resource/a/mcp",
			"https://b.example.test:8443/.well-known/oauth-protected-resource/a/mcp"},
	}
	for _, tc := range tests {
		t.Run(tc.resource, func(t *testing.T) {
			m, err := NewMetadata(tc.resource, []string{"https://auth.example.test"}, []string{ScopeAgent})
			if err != nil {
				t.Fatalf("NewMetadata() error = %v", err)
			}
			if got := m.Path(); got != tc.wantPath {
				t.Errorf("Path() = %q, want %q", got, tc.wantPath)
			}
			if got := m.URL(); got != tc.wantURL {
				t.Errorf("URL() = %q, want %q", got, tc.wantURL)
			}
		})
	}
}

func TestNewMetadataRefuses(t *testing.T) {
	servers, scopes := []string{"https://auth.example.test"}, []string{ScopeAgent}
	tests := []struct {
		name     string
		resource string
		servers  []string
		scopes   []string
	}{
		{"http resource", "http://b.example.test/mcp", servers, scopes},
		{"relative resource", "/mcp", servers, scopes},
		{"resource with a fragment", "https://b.example.test/mcp#f", servers, scopes},
		{"resource with a query", "https://b.example.test/mcp?q=1", servers, scopes},
		{"resource not canonical", "https://B.example.test/mcp", servers, scopes},
		{"resource with a trailing slash at the root", "https://b.example.test/", servers, scopes},
		{"no authorization server", "https://b.example.test/mcp", nil, scopes},
		{"http authorization server", "https://b.example.test/mcp",
			[]string{"http://auth.example.test"}, scopes},
		{"no scope", "https://b.example.test/mcp", servers, nil},
		{"scope with a space", "https://b.example.test/mcp", servers, []string{"a b"}},
		{"offline_access scope", "https://b.example.test/mcp", servers, []string{"offline_access"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewMetadata(tc.resource, tc.servers, tc.scopes); err == nil {
				t.Error("NewMetadata() error = nil, want an error")
			}
		})
	}
}

func TestMetadataServesTheDocument(t *testing.T) {
	servers := []string{"https://auth.example.test", "https://id.example.test/realms/a"}
	m, err := NewMetadata("https://b.example.test/mcp", servers, []string{ScopeAgent})
	if err != nil {
		t.Fatal(err)
	}
	servers[0] = "https://changed.example.test" // NewMetadata keeps its own copy
	if got := m.Resource(); got != "https://b.example.test/mcp" {
		t.Errorf("Resource() = %q, want the resource it was made for", got)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			rec := httptest.NewRecorder()
			m.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, m.Path(), nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if method == http.MethodHead {
				if rec.Body.Len() != 0 {
					t.Errorf("HEAD has a body of %d bytes", rec.Body.Len())
				}
				return
			}
			var doc map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("body is not JSON: %v", err)
			}
			want := map[string]any{
				"resource":                 "https://b.example.test/mcp",
				"authorization_servers":    []any{"https://auth.example.test", "https://id.example.test/realms/a"},
				"scopes_supported":         []any{ScopeAgent},
				"bearer_methods_supported": []any{"header"},
			}
			for k, v := range want {
				got, _ := json.Marshal(doc[k])
				w, _ := json.Marshal(v)
				if string(got) != string(w) {
					t.Errorf("%s = %s, want %s", k, got, w)
				}
			}
			if len(doc) != len(want) {
				t.Errorf("document has keys %v, want only %v", slices.Sorted(maps.Keys(doc)), slices.Sorted(maps.Keys(want)))
			}
		})
	}
}

func TestMetadataRefusesOtherMethods(t *testing.T) {
	m, err := NewMetadata("https://b.example.test", []string{"https://a.example.test"}, []string{ScopeAgent})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, m.Path(), strings.NewReader("{}")))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Errorf("Allow = %q, want \"GET, HEAD\"", allow)
	}
}
