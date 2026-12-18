package config

import (
	"net/url"
	"slices"
	"strings"
)

// AuthServers returns the issuer URLs in AgentAuthServers, split on white
// space, or nil when there are none.
func (s Settings) AuthServers() []string {
	f := strings.Fields(s.AgentAuthServers)
	if len(f) == 0 {
		return nil
	}
	return f
}

// checkAgents checks the settings that serve the MCP endpoint to agents over
// HTTPS in cluster mode: all three, each well formed. Cluster mode always
// serves the endpoint, and only behind agents' tokens.
func (s Settings) checkAgents(p *problems) {
	servers := s.AuthServers()
	set := []struct {
		name string
		ok   bool
	}{
		{"mcp_resource", s.MCPResource != ""},
		{"agent_auth_servers", len(servers) > 0},
		{"agents_file", s.AgentsFile != ""},
	}
	var missing []string
	anySet := s.AgentAuthServers != ""
	for _, f := range set {
		anySet = anySet || f.ok
		if !f.ok {
			missing = append(missing, f.name)
		}
	}
	if !anySet {
		p.unsafef("mcp_resource, agent_auth_servers and agents_file are not set: cluster " +
			"mode serves the MCP endpoint to agents only behind access tokens that one of " +
			"agent_auth_servers issued for mcp_resource, to the agents in agents_file")
		return
	}
	if len(missing) > 0 {
		p.invalidf("%s not set: set all three of mcp_resource, agent_auth_servers "+
			"and agents_file to serve the MCP endpoint to agents, or none",
			strings.Join(missing, " and "))
	}
	if s.MCPResource != "" {
		checkResource(p, s.MCPResource)
	}
	seen := make(map[string]bool, len(servers))
	for _, srv := range servers {
		if seen[srv] {
			p.invalidf("agent_auth_servers names %q twice", srv)
			continue
		}
		seen[srv] = true
		checkIssuer(p, "agent_auth_servers", srv)
	}
}

// checkResource checks the broker's MCP resource identifier: an absolute
// https URL with no fragment (RFC 8707), no query and no user, written in the
// canonical form the MCP authorization specification gives, with a lower-case
// scheme and host and no trailing slash after the host.
func checkResource(p *problems, resource string) {
	u, err := url.Parse(resource)
	if err != nil {
		p.invalidf("mcp_resource is not a URL: it must be an https URL")
		return
	}
	switch {
	case strings.EqualFold(u.Scheme, "http"):
		p.unsafef("mcp_resource uses http: agents' tokens must only be sent over https")
		return
	case !strings.EqualFold(u.Scheme, "https") || u.Host == "":
		p.invalidf("mcp_resource is not an absolute https URL with a host")
		return
	}
	bad := false
	if u.User != nil {
		p.invalidf("mcp_resource has a user in it: a resource URL holds no credentials")
		bad = true
	}
	if u.RawQuery != "" || u.ForceQuery {
		p.invalidf("mcp_resource has a query: the broker's resource URL has none")
		bad = true
	}
	if u.Fragment != "" || strings.Contains(resource, "#") {
		p.invalidf("mcp_resource has a fragment: a resource indicator must not (RFC 8707)")
		bad = true
	}
	if bad {
		return
	}
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	canonical := "https://" + strings.ToLower(u.Host) + path
	if canonical != resource {
		p.invalidf("mcp_resource is not in canonical form: write it as %q", canonical)
	}
	if path == "" {
		p.invalidf("mcp_resource has no path: the MCP endpoint is served at its path, " +
			"and the root is the board's; add one, such as /mcp")
		return
	}
	checkResourcePath(p, u.Path)
}

// boardPaths are the paths of the broker's own routes in cluster mode,
// each with everything under it: the board, people's sign-in and the
// well-known metadata documents, the MCP endpoint's own included. The MCP
// endpoint is served beside them at mcp_resource's path, and would hide
// the one it took.
var boardPaths = []string{"/board", "/auth", "/.well-known"}

// checkResourcePath checks the unescaped path of the MCP resource: one the
// server matches as written, with no empty, "." or ".." segment, and not
// one of the board's routes nor under one.
func checkResourcePath(p *problems, path string) {
	segments := strings.Split(strings.TrimSuffix(path, "/"), "/")[1:]
	if slices.ContainsFunc(segments, func(s string) bool { return s == "" || s == "." || s == ".." }) {
		p.invalidf("mcp_resource's path %q has an empty, \".\" or \"..\" segment: "+
			"write the path the endpoint is served at as it is, such as /mcp", path)
		return
	}
	for _, b := range boardPaths {
		if path == b || strings.HasPrefix(path, b+"/") {
			p.invalidf("mcp_resource's path %q is the board's %s, or under it: the MCP endpoint "+
				"would hide the board's own routes; use a path of its own, such as /mcp", path, b)
			return
		}
	}
}
