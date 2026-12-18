package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// fakeAS answers HTTP requests from memory, so unit tests open no socket.
type fakeAS struct {
	mu    sync.Mutex
	pages map[string]fakePage
	hits  map[string]int
}

type fakePage struct {
	status   int
	body     string
	location string
}

func newFakeAS() *fakeAS {
	return &fakeAS{pages: map[string]fakePage{}, hits: map[string]int{}}
}

func (f *fakeAS) set(url string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages[url] = fakePage{status: status, body: body}
}

func (f *fakeAS) redirect(url, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages[url] = fakePage{status: http.StatusFound, location: to}
}

func (f *fakeAS) count(url string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[url]
}

func (f *fakeAS) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := r.URL.String()
	f.hits[u]++
	p, ok := f.pages[u]
	if !ok {
		p = fakePage{status: http.StatusNotFound, body: "not found"}
	}
	h := http.Header{}
	if p.location != "" {
		h.Set("Location", p.location)
	}
	return &http.Response{
		StatusCode: p.status, Header: h, Request: r,
		Body: io.NopCloser(strings.NewReader(p.body)),
	}, nil
}

const testIssuer = "https://auth.example.test"

func asMetadata(issuer, jwks string) string {
	b, _ := json.Marshal(map[string]string{"issuer": issuer, "jwks_uri": jwks})
	return string(b)
}

func TestDiscoverFindsTheKeySet(t *testing.T) {
	tests := []struct {
		name     string
		issuer   string
		metadata string // the URL that serves the metadata
	}{
		{"oauth metadata", testIssuer, testIssuer + "/.well-known/oauth-authorization-server"},
		{"openid configuration", testIssuer, testIssuer + "/.well-known/openid-configuration"},
		{"oauth metadata, issuer with a path", testIssuer + "/tenant",
			testIssuer + "/.well-known/oauth-authorization-server/tenant"},
		{"openid configuration inserted", testIssuer + "/tenant",
			testIssuer + "/.well-known/openid-configuration/tenant"},
		{"openid configuration appended", testIssuer + "/tenant",
			testIssuer + "/tenant/.well-known/openid-configuration"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			as := newFakeAS()
			as.set(tc.metadata, http.StatusOK, asMetadata(tc.issuer, testIssuer+"/jwks"))
			got, err := discover(t.Context(), newHTTPClient(&http.Client{Transport: as}), tc.issuer)
			if err != nil {
				t.Fatalf("discover() error = %v", err)
			}
			if got != testIssuer+"/jwks" {
				t.Errorf("discover() = %q, want %q", got, testIssuer+"/jwks")
			}
		})
	}
}

func TestDiscoverTriesTheURLsInOrder(t *testing.T) {
	as := newFakeAS()
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/first"))
	as.set(testIssuer+"/.well-known/openid-configuration", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/second"))
	got, err := discover(t.Context(), newHTTPClient(&http.Client{Transport: as}), testIssuer)
	if err != nil || got != testIssuer+"/first" {
		t.Errorf("discover() = %q, %v; want the RFC 8414 document's %q", got, err, testIssuer+"/first")
	}
}

func TestDiscoverRefusesBadMetadata(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
	}{
		{"another issuer", asMetadata("https://evil.example.test", testIssuer+"/jwks")},
		{"issuer with a trailing slash", asMetadata(testIssuer+"/", testIssuer+"/jwks")},
		{"http jwks_uri", asMetadata(testIssuer, "http://auth.example.test/jwks")},
		{"no jwks_uri", asMetadata(testIssuer, "")},
		{"not JSON", "<html>"},
		{"too large", `{"issuer":"` + testIssuer + `","x":"` + strings.Repeat("a", maxDocBytes) + `"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			as := newFakeAS()
			as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK, tc.metadata)
			got, err := discover(t.Context(), newHTTPClient(&http.Client{Transport: as}), testIssuer)
			if err == nil {
				t.Fatalf("discover() = %q, want an error", got)
			}
		})
	}
}

func TestDiscoverFollowsNoRedirectToHTTP(t *testing.T) {
	as := newFakeAS()
	as.redirect(testIssuer+"/.well-known/oauth-authorization-server",
		"http://auth.example.test/.well-known/oauth-authorization-server")
	as.set("http://auth.example.test/.well-known/oauth-authorization-server", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/jwks"))
	if _, err := discover(t.Context(), newHTTPClient(&http.Client{Transport: as}), testIssuer); err == nil {
		t.Fatal("discover() error = nil, want an error")
	}
	if n := as.count("http://auth.example.test/.well-known/oauth-authorization-server"); n != 0 {
		t.Errorf("followed the redirect to http %d times", n)
	}
}

func TestNewHTTPClientBoundsTheTimeout(t *testing.T) {
	if c := newHTTPClient(nil); c.Timeout != fetchTimeout {
		t.Errorf("Timeout = %v, want %v", c.Timeout, fetchTimeout)
	}
	orig := &http.Client{Timeout: 10 * fetchTimeout}
	if c := newHTTPClient(orig); c.Timeout != fetchTimeout || orig.CheckRedirect != nil {
		t.Errorf("Timeout = %v, want %v, and the caller's client unchanged", c.Timeout, fetchTimeout)
	}
}
