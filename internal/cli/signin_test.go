package cli

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// People's sign-in is configured from the settings, the groups scope
// included, so a provider that sends groups only for it gives people roles.
func TestSignInConfigFromSettings(t *testing.T) {
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{
		OIDCIssuer: "https://id.example.test", OIDCClientID: "dispatchyard",
		OIDCClientSecret: "test-secret", PublicURL: "https://dy.example.test",
		OIDCGroupsScope: "groups", MasterKeyFile: filepath.Join(dir, "master.key"),
	}
	got, err := signInConfig(s)
	if err != nil {
		t.Fatal(err)
	}
	if got.Issuer != s.OIDCIssuer || got.ClientID != s.OIDCClientID || got.ClientSecret != "test-secret" ||
		got.PublicURL != s.PublicURL || got.GroupsScope != "groups" {
		t.Errorf("signInConfig() = %+v, want the settings' sign-in", got)
	}
	// Every broker of the cluster reads the same master key, so each
	// finishes the sign-ins the others start.
	again, err := signInConfig(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.LoginKey) != 32 || !bytes.Equal(got.LoginKey, again.LoginKey) {
		t.Errorf("the login key is %d bytes and differs between two reads, want the same 32", len(got.LoginKey))
	}
}

func TestSignInConfigNeedsTheMasterKey(t *testing.T) {
	s := config.Settings{MasterKeyFile: filepath.Join(t.TempDir(), "missing.key")}
	if _, err := signInConfig(s); err == nil {
		t.Error("signInConfig() with no master key file = nil error")
	}
}
