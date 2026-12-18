package config

import (
	"errors"
	"strings"
	"testing"
)

// oidc_groups_scope is opt-in: empty by default, one scope token when set,
// and only in cluster mode, where people sign in.
func TestValidateGroupsScope(t *testing.T) {
	for _, scope := range []string{"", "groups", "memberOf", "urn:example:groups"} {
		t.Run("accepts "+scope, func(t *testing.T) {
			if err := with(goodCluster(), func(s *Settings) { s.OIDCGroupsScope = scope }).Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
	for _, scope := range []string{"groups email", " groups", `gr"oups`, `gr\oups`, "grüppen", "openid", "email", "profile"} {
		t.Run("refuses "+scope, func(t *testing.T) {
			err := with(goodCluster(), func(s *Settings) { s.OIDCGroupsScope = scope }).Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "oidc_groups_scope") {
				t.Errorf("Validate() = %v, want oidc_groups_scope refused", err)
			}
		})
	}
	t.Run("refuses it in local mode", func(t *testing.T) {
		err := with(goodLocal(), func(s *Settings) { s.OIDCGroupsScope = "groups" }).Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "oidc_groups_scope") ||
			!strings.Contains(err.Error(), "no effect in local mode") {
			t.Errorf("Validate() = %v, want oidc_groups_scope refused in local mode", err)
		}
	})
}

func TestLoadReadsTheGroupsScope(t *testing.T) {
	env := []string{
		"DISPATCHYARD_MODE=cluster", "DISPATCHYARD_POSTGRES_DSN=postgres://broker@db.example.test/dy",
		"DISPATCHYARD_LISTEN=:8443", "DISPATCHYARD_TLS_CERT_FILE=/etc/dy/tls.crt",
		"DISPATCHYARD_TLS_KEY_FILE=/etc/dy/tls.key", "DISPATCHYARD_OIDC_ISSUER=https://id.example.test",
		"DISPATCHYARD_OIDC_CLIENT_ID=dispatchyard", "DISPATCHYARD_OIDC_CLIENT_SECRET=test-client-secret",
		"DISPATCHYARD_PUBLIC_URL=https://b.example.test", "DISPATCHYARD_ROLES_FILE=/etc/dy/roles.json",
		"DISPATCHYARD_MCP_RESOURCE=https://b.example.test/mcp",
		"DISPATCHYARD_AGENT_AUTH_SERVERS=https://auth.example.test",
		"DISPATCHYARD_AGENTS_FILE=/etc/dy/agents.json",
		"DISPATCHYARD_OIDC_GROUPS_SCOPE=groups",
	}
	s, err := Load("", env)
	if err != nil || s.OIDCGroupsScope != "groups" {
		t.Fatalf("Load() = %q, %v; want the groups scope", s.OIDCGroupsScope, err)
	}
}
