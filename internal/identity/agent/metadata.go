// Package agent checks who an agent is when it calls the broker's MCP
// endpoint over HTTPS. The broker is an OAuth 2.1 resource server, as the
// MCP authorization specification requires: it publishes its protected
// resource metadata (RFC 9728), accepts only bearer tokens from the
// Authorization header that an authorization server it trusts issued for
// the broker's own resource URL (RFC 8707), and maps each token's client to
// a registered agent with its owner and customer.
//
// A token is checked and dropped: it is never logged, stored or sent on.
// What handlers get is an Identity, which holds no token. SPEC.md lists the
// revision of the specification this package was built against and each of
// its requirements with the test that covers it.
//
// Agents started over stdio do not use this package; they take their token
// from the environment (see package local).
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ScopeAgent is the scope an agent's token needs to call the broker's MCP
// endpoint. It is the only scope the broker defines, so it has no hierarchy.
const ScopeAgent = "dispatchyard:agent"

// wellKnownPath is the well-known URI suffix of protected resource metadata
// (RFC 9728 section 3).
const wellKnownPath = "/.well-known/oauth-protected-resource"

// Metadata is the broker's protected resource metadata document (RFC 9728),
// served as an http.Handler.
type Metadata struct {
	resource string
	path     string
	url      string
	body     []byte
}

var _ http.Handler = (*Metadata)(nil)

// NewMetadata returns the metadata of the resource at the canonical https
// URL resource, whose tokens the authorization servers (issuer URLs, at
// least one) issue with the given scopes.
func NewMetadata(resource string, servers, scopes []string) (*Metadata, error) {
	u, err := parseResource(resource)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, errors.New("agent: no authorization server")
	}
	for _, s := range servers {
		if err := checkHTTPS(s); err != nil {
			return nil, fmt.Errorf("agent: authorization server: %w", err)
		}
	}
	if len(scopes) == 0 {
		return nil, errors.New("agent: no scope")
	}
	for _, s := range scopes {
		// RFC 6749 section 3.3 scope tokens; offline_access is not a
		// resource requirement (MCP authorization, Refresh Tokens).
		if s == "" || strings.ContainsAny(s, " \"\\") || s == "offline_access" {
			return nil, fmt.Errorf("agent: unusable scope %q", s)
		}
	}
	// RFC 9728 section 3: the well-known suffix goes between the host and
	// the path, with any terminating slash after the host removed.
	path := wellKnownPath + u.EscapedPath()
	body, err := json.Marshal(struct {
		Resource               string   `json:"resource"`
		AuthorizationServers   []string `json:"authorization_servers"`
		ScopesSupported        []string `json:"scopes_supported"`
		BearerMethodsSupported []string `json:"bearer_methods_supported"`
	}{resource, slices.Clone(servers), slices.Clone(scopes), []string{"header"}})
	if err != nil {
		return nil, fmt.Errorf("agent: metadata: %w", err)
	}
	return &Metadata{
		resource: resource,
		path:     path,
		url:      u.Scheme + "://" + u.Host + path,
		body:     body,
	}, nil
}

// Resource returns the resource identifier the document describes: the
// broker's canonical MCP URL.
func (m *Metadata) Resource() string { return m.resource }

// Path returns the path the document is served at, to route it.
func (m *Metadata) Path() string { return m.path }

// URL returns the document's absolute URL, as WWW-Authenticate names it.
func (m *Metadata) URL() string { return m.url }

// ServeHTTP answers GET and HEAD with the document, and any other method
// with 405.
func (m *Metadata) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	// A failed write means the client has gone; there is no one to tell.
	_, _ = w.Write(m.body)
}

// parseResource parses a resource URL that must already be in the canonical
// form the MCP authorization specification gives: absolute https, a
// lower-case scheme and host, no trailing slash after the host, and no
// query, fragment or user.
func parseResource(resource string) (*url.URL, error) {
	if err := checkHTTPS(resource); err != nil {
		return nil, fmt.Errorf("agent: resource: %w", err)
	}
	u, err := url.Parse(resource)
	if err != nil {
		return nil, fmt.Errorf("agent: resource: %w", err)
	}
	if c := canonical(u); c != resource {
		return nil, fmt.Errorf("agent: resource %q is not canonical; want %q", resource, c)
	}
	return u, nil
}

// canonical returns u's canonical form: lower-case scheme and host, and no
// path when the path is only "/".
func canonical(u *url.URL) string {
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + path
}

// checkHTTPS checks that s is an absolute https URL with a host and no
// query, fragment or user.
func checkHTTPS(s string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return errors.New("not a URL")
	case !strings.EqualFold(u.Scheme, "https") || u.Host == "":
		return errors.New("not an absolute https URL")
	case u.User != nil, u.RawQuery != "", u.ForceQuery, u.Fragment != "", strings.Contains(s, "#"):
		return errors.New("has a user, query or fragment")
	}
	return nil
}
