package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// withAgents returns goodCluster with the settings that serve the MCP
// endpoint to agents over HTTPS, which cluster mode requires.
func withAgents() Settings {
	return with(goodCluster(), func(s *Settings) {
		s.MCPResource = "https://broker.example.test/mcp"
		s.AgentAuthServers = "https://auth.example.test"
		s.AgentsFile = "/etc/dispatchyard/agents.json"
	})
}

// noAgents returns goodCluster without the agent settings.
func noAgents() Settings {
	return with(goodCluster(), func(s *Settings) {
		s.MCPResource, s.AgentAuthServers, s.AgentsFile = "", "", ""
	})
}

func TestValidateAcceptsAgentSettings(t *testing.T) {
	tests := []struct {
		name string
		s    Settings
	}{
		{name: "cluster with agents", s: withAgents()},
		{name: "resource with a port", s: with(withAgents(), func(s *Settings) {
			s.MCPResource = "https://broker.example.test:8443/mcp"
		})},
		{name: "two authorization servers", s: with(withAgents(), func(s *Settings) {
			s.AgentAuthServers = "https://auth.example.test https://id.example.test/realms/agents"
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.s.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestValidateRefusesAgentSettings(t *testing.T) {
	tests := []struct {
		name        string
		s           Settings
		wantUnsafe  bool
		wantInvalid bool
		wantMsg     []string
	}{
		// All three, always: cluster mode serves MCP to agents only
		// behind their tokens.
		{
			name:       "cluster without the agent settings",
			s:          noAgents(),
			wantUnsafe: true,
			wantMsg:    []string{"mcp_resource", "agent_auth_servers", "agents_file", "cluster mode"},
		},
		{
			name:        "resource without the rest",
			s:           with(noAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test/mcp" }),
			wantInvalid: true,
			wantMsg:     []string{"agent_auth_servers", "agents_file", "all three"},
		},
		{
			name:        "agents file without the rest",
			s:           with(noAgents(), func(s *Settings) { s.AgentsFile = "/etc/agents.json" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "agent_auth_servers"},
		},
		{
			name:        "resource at the root, where the board is",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "path", "/mcp"},
		},
		{
			name:        "only white space in the servers",
			s:           with(withAgents(), func(s *Settings) { s.AgentAuthServers = "  " }),
			wantInvalid: true,
			wantMsg:     []string{"agent_auth_servers"},
		},

		// The resource.
		{
			name:       "http resource",
			s:          with(withAgents(), func(s *Settings) { s.MCPResource = "http://b.example.test/mcp" }),
			wantUnsafe: true,
			wantMsg:    []string{"mcp_resource", "https"},
		},
		{
			name:        "resource without a scheme",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "b.example.test/mcp" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource"},
		},
		{
			name:        "resource with a fragment",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test/mcp#x" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "fragment"},
		},
		{
			name:        "resource with a query",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test/mcp?a=b" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "query"},
		},
		{
			name:        "resource with capitals in the host",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://B.example.test/mcp" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", `"https://b.example.test/mcp"`},
		},
		{
			name:        "resource with a trailing slash at the root",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test/" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", `"https://b.example.test"`},
		},
		{
			name:        "resource with a user",
			s:           with(withAgents(), func(s *Settings) { s.MCPResource = "https://u:pw@b.example.test/mcp" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "user"},
		},

		// The authorization servers.
		{
			name:       "http authorization server",
			s:          with(withAgents(), func(s *Settings) { s.AgentAuthServers = "http://auth.example.test" }),
			wantUnsafe: true,
			wantMsg:    []string{"agent_auth_servers", "https"},
		},
		{
			name: "one bad server of two",
			s: with(withAgents(), func(s *Settings) {
				s.AgentAuthServers = "https://auth.example.test https://auth.example.test/?x=1"
			}),
			wantInvalid: true,
			wantMsg:     []string{"agent_auth_servers", "query"},
		},
		{
			name: "the same server twice",
			s: with(withAgents(), func(s *Settings) {
				s.AgentAuthServers = "https://auth.example.test https://auth.example.test"
			}),
			wantInvalid: true,
			wantMsg:     []string{"agent_auth_servers", "twice"},
		},

		// Local mode.
		{
			name:        "local with a resource",
			s:           with(goodLocal(), func(s *Settings) { s.MCPResource = "https://b.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"mcp_resource", "no effect in local mode"},
		},
		{
			name:        "local with servers",
			s:           with(goodLocal(), func(s *Settings) { s.AgentAuthServers = "https://a.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"agent_auth_servers", "no effect in local mode"},
		},
		{
			name:        "local with an agents file",
			s:           with(goodLocal(), func(s *Settings) { s.AgentsFile = "/etc/agents.json" }),
			wantInvalid: true,
			wantMsg:     []string{"agents_file", "no effect in local mode"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.s.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if got := errors.Is(err, ErrUnsafe); got != tc.wantUnsafe {
				t.Errorf("errors.Is(err, ErrUnsafe) = %v, want %v; err:\n%v", got, tc.wantUnsafe, err)
			}
			if got := errors.Is(err, ErrInvalid); got != tc.wantInvalid {
				t.Errorf("errors.Is(err, ErrInvalid) = %v, want %v; err:\n%v", got, tc.wantInvalid, err)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestAuthServersSplitsOnWhiteSpace(t *testing.T) {
	s := Settings{AgentAuthServers: " https://a.example.test\thttps://b.example.test/x \n"}
	want := []string{"https://a.example.test", "https://b.example.test/x"}
	if got := s.AuthServers(); !slices.Equal(got, want) {
		t.Errorf("AuthServers() = %q, want %q", got, want)
	}
	if got := (Settings{}).AuthServers(); got != nil {
		t.Errorf("AuthServers() of nothing = %q, want nil", got)
	}
}

func TestLoadAgentSettingsFromTheEnvironment(t *testing.T) {
	env := append(slices.Clone(clusterEnv),
		"DISPATCHYARD_MCP_RESOURCE=https://broker.example.test/mcp",
		"DISPATCHYARD_AGENT_AUTH_SERVERS=https://auth.example.test",
		"DISPATCHYARD_AGENTS_FILE=/etc/dispatchyard/agents.json",
	)
	got, err := Load("", env)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := with(wantCluster, func(s *Settings) {
		s.MCPResource = "https://broker.example.test/mcp"
		s.AgentAuthServers = "https://auth.example.test"
		s.AgentsFile = "/etc/dispatchyard/agents.json"
	})
	if got != want {
		t.Errorf("Load() =\n %+v\nwant\n %+v", got, want)
	}
}

// The MCP endpoint is served at mcp_resource's path, beside the board's own
// routes, so a path that would hide one of them, or that the server would
// read as another path, is refused when the settings load.
func TestValidateRefusesAResourcePathOfTheBoard(t *testing.T) {
	for _, path := range []string{
		"/board", "/board/", "/board/blockers",
		"/auth", "/auth/", "/auth/login", "/auth/callback", "/auth/logout",
		"/.well-known", "/.well-known/oauth-protected-resource", "/.well-known/openid-configuration",
		"/%62oard", "/auth%2Flogin",
	} {
		t.Run(path, func(t *testing.T) {
			err := with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test" + path }).Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "mcp_resource") ||
				!strings.Contains(err.Error(), "board") {
				t.Errorf("Validate() = %v, want mcp_resource refused as a path of the board's", err)
			}
		})
	}
	for _, path := range []string{"/mcp/../board", "/mcp/./x", "/mcp//x", "/.."} {
		t.Run(path, func(t *testing.T) {
			err := with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test" + path }).Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "mcp_resource") {
				t.Errorf("Validate() = %v, want mcp_resource refused", err)
			}
		})
	}
	for _, path := range []string{"/mcp", "/mcp/", "/boards", "/authority/mcp", "/api/board", "/well-known"} {
		t.Run(path, func(t *testing.T) {
			if err := with(withAgents(), func(s *Settings) { s.MCPResource = "https://b.example.test" + path }).Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
}

// Load refuses settings whose MCP resource would take the board's path.
func TestLoadRefusesAResourcePathOfTheBoard(t *testing.T) {
	env := []string{
		"DISPATCHYARD_MODE=cluster", "DISPATCHYARD_POSTGRES_DSN=postgres://broker@db.example.test/dy",
		"DISPATCHYARD_LISTEN=:8443", "DISPATCHYARD_TLS_CERT_FILE=/etc/dy/tls.crt",
		"DISPATCHYARD_TLS_KEY_FILE=/etc/dy/tls.key", "DISPATCHYARD_OIDC_ISSUER=https://id.example.test",
		"DISPATCHYARD_OIDC_CLIENT_ID=dispatchyard", "DISPATCHYARD_OIDC_CLIENT_SECRET=test-client-secret",
		"DISPATCHYARD_PUBLIC_URL=https://b.example.test", "DISPATCHYARD_ROLES_FILE=/etc/dy/roles.json",
		"DISPATCHYARD_MCP_RESOURCE=https://b.example.test/auth/callback",
		"DISPATCHYARD_AGENT_AUTH_SERVERS=https://auth.example.test",
		"DISPATCHYARD_AGENTS_FILE=/etc/dy/agents.json",
	}
	if _, err := Load("", env); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "/auth/callback") {
		t.Fatalf("Load() = %v, want the resource path refused", err)
	}
}
