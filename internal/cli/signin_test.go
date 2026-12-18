package cli

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/config"
)

// People's sign-in is configured from the settings, the groups scope
// included, so a provider that sends groups only for it gives people roles.
func TestSignInConfigFromSettings(t *testing.T) {
	s := config.Settings{
		OIDCIssuer: "https://id.example.test", OIDCClientID: "dispatchyard",
		OIDCClientSecret: "test-secret", PublicURL: "https://dy.example.test",
		OIDCGroupsScope: "groups",
	}
	got := signInConfig(s)
	if got.Issuer != s.OIDCIssuer || got.ClientID != s.OIDCClientID || got.ClientSecret != "test-secret" ||
		got.PublicURL != s.PublicURL || got.GroupsScope != "groups" {
		t.Errorf("signInConfig() = %+v, want the settings' sign-in", got)
	}
}
