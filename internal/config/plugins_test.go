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
		accounts := func(s *Settings) { s.ModelAccountsPlugin = "model-accounts" }
		if err := with(with(s, plugins), accounts).Validate(); err != nil {
			t.Errorf("%s, model accounts: %v", name, err)
		}
		err = with(s, accounts).Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "model_accounts_plugin is set without plugins_file") {
			t.Errorf("%s, model accounts without the file: %v", name, err)
		}
	}
}

// plugins_sandbox is landlock, the default, or none.
func TestValidatePluginsSandbox(t *testing.T) {
	for _, v := range []string{"", SandboxLandlock, SandboxNone} {
		if err := with(goodCluster(), func(s *Settings) { s.PluginsSandbox = v }).Validate(); err != nil {
			t.Errorf("plugins_sandbox %q: %v", v, err)
		}
	}
	err := with(goodCluster(), func(s *Settings) { s.PluginsSandbox = "seccomp" }).Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "plugins_sandbox") {
		t.Errorf("plugins_sandbox seccomp: %v, want an ErrInvalid about it", err)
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

// In cluster mode, runners names each customer's machine and its runner
// plugin, which the plugins file approves; local mode has no machines to
// name.
func TestValidateRunners(t *testing.T) {
	runners := func(v string) func(*Settings) {
		return func(s *Settings) { s.PluginsFile = "/etc/dispatchyard/plugins.json"; s.Runners = v }
	}
	s := with(goodCluster(), runners(" acme/builder-1=ssh, acme/pod-1 = kube ,globex/builder-1=ssh"))
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := s.RunnerPlugins(); len(got) != 3 || got[RunnerMachine{"acme", "builder-1"}] != "ssh" ||
		got[RunnerMachine{"acme", "pod-1"}] != "kube" || got[RunnerMachine{"globex", "builder-1"}] != "ssh" {
		t.Errorf("RunnerPlugins = %v", got)
	}
	for v, want := range map[string]string{
		"acme/builder-1":                         "not customer/machine=plugin",
		"builder-1=ssh":                          "not customer/machine=plugin",
		"/builder-1=ssh":                         "not customer/machine=plugin",
		"acme/=ssh":                              "not customer/machine=plugin",
		"acme/a/b=ssh":                           "not customer/machine=plugin",
		"acme/builder-1=":                        "not customer/machine=plugin",
		"acme/builder-1=ssh,acme/builder-1=kube": "named twice",
	} {
		if err := with(goodCluster(), runners(v)).Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("runners %q: %v, want %q", v, err, want)
		}
	}
	noFile := func(s *Settings) { s.Runners = "acme/builder-1=ssh" }
	if err := with(goodCluster(), noFile).Validate(); err == nil || !strings.Contains(err.Error(), "without plugins_file") {
		t.Errorf("runners without the plugins file: %v", err)
	}
	if err := with(goodLocal(), runners("acme/builder-1=ssh")).Validate(); err == nil ||
		!strings.Contains(err.Error(), "runners has no effect in local mode") {
		t.Errorf("runners in local mode: %v", err)
	}
}
