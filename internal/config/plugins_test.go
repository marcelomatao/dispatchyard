package config

import (
	"errors"
	"strings"
	"testing"
)

// Plugins can be approved in either mode; their directory needs the file
// and an absolute path.
func TestValidatePlugins(t *testing.T) {
	plugins := func(s *Settings) {
		s.PluginsFile = "/etc/dispatchyard/plugins.json"
		s.PluginsDir = "/var/lib/dispatchyard/plugins"
	}
	for name, s := range map[string]Settings{"local": goodLocal(), "cluster": goodCluster()} {
		if err := with(s, plugins).Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for what, change := range map[string]func(*Settings){
			"a directory without the file": func(s *Settings) { s.PluginsFile = "" },
			"a relative directory":         func(s *Settings) { s.PluginsDir = "plugins" },
		} {
			err := with(with(s, plugins), change).Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "plugins_dir") {
				t.Errorf("%s, %s: %v, want an ErrInvalid about plugins_dir", name, what, err)
			}
		}
		notifier := func(s *Settings) { s.NotifierPlugin = "slack" }
		if err := with(with(s, plugins), notifier).Validate(); err != nil {
			t.Errorf("%s, a notifier: %v", name, err)
		}
		err := with(s, notifier).Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "notifier_plugin is set without plugins_file") {
			t.Errorf("%s, a notifier without the file: %v", name, err)
		}
	}
}

// In cluster mode, the vault plugin can stand in for the answer key's
// file, and needs the plugins file that approves it.
func TestValidateVaultPlugin(t *testing.T) {
	vault := func(s *Settings) {
		s.PluginsFile = "/etc/dispatchyard/plugins.json"
		s.VaultPlugin = "openbao"
		s.AnswerKeyFile = ""
	}
	if err := with(goodCluster(), vault).Validate(); err != nil {
		t.Errorf("a vault for the answer key: %v", err)
	}
	err := with(with(goodCluster(), vault), func(s *Settings) { s.PluginsFile = "" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "vault_plugin is set without plugins_file") {
		t.Errorf("no plugins file: %v", err)
	}
	err = with(goodCluster(), func(s *Settings) { s.AnswerKeyFile = "" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answer_key_file is not set") {
		t.Errorf("neither: %v", err)
	}
	err = with(goodLocal(), func(s *Settings) { s.VaultPlugin = "openbao" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "vault_plugin has no effect in local mode") {
		t.Errorf("in local mode: %v", err)
	}
}

// vault_address is where steps trade their wrapped keys: https, or http on
// loopback only, and only with a vault.
func TestValidateVaultAddress(t *testing.T) {
	vault := func(address string) func(*Settings) {
		return func(s *Settings) {
			s.PluginsFile, s.VaultPlugin, s.VaultAddress = "/etc/dispatchyard/plugins.json", "openbao", address
		}
	}
	for _, ok := range []string{"https://bao.example.com:8200", "http://127.0.0.1:8200", "http://localhost:8200", "http://[::1]:8200/"} {
		if err := with(goodCluster(), vault(ok)).Validate(); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for address, want := range map[string]error{
		"http://bao.example.com:8200":        ErrUnsafe,
		"ftp://bao.example.com":              ErrInvalid,
		"https://bao.example.com/v1":         ErrInvalid,
		"https://user@bao.example.com":       ErrInvalid,
		"https://bao.example.com?x=1":        ErrInvalid,
		"bao.example.com:8200":               ErrInvalid,
		"http://localhost.evil.example:8200": ErrUnsafe,
	} {
		if err := with(goodCluster(), vault(address)).Validate(); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", address, err, want)
		}
	}
	err := with(goodCluster(), func(s *Settings) { s.VaultAddress = "https://bao.example.com" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "vault_address is set without vault_plugin") {
		t.Errorf("no vault: %v", err)
	}
	err = with(goodLocal(), func(s *Settings) { s.VaultAddress = "https://bao.example.com" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "vault_address has no effect in local mode") {
		t.Errorf("in local mode: %v", err)
	}
}
