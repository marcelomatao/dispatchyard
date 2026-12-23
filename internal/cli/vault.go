package cli

import (
	"context"
	"encoding/base64"
	"fmt"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// brokerVault is the vault plugin the broker takes its secrets from.
type brokerVault struct {
	plugin *plugins.Plugin
	vault  vaultv1.VaultClient
}

// openVault starts the vault plugin that the settings s name, if any. The
// broker keeps it running until close.
func openVault(ctx context.Context, s config.Settings) (*brokerVault, error) {
	if s.VaultPlugin == "" {
		return nil, nil
	}
	a, err := plugins.LoadApprovals(s.PluginsFile)
	if err != nil {
		return nil, err
	}
	h := plugins.Host{Approvals: a, Dir: s.PluginsDir}
	p, err := h.Start(ctx, s.VaultPlugin)
	if err != nil {
		return nil, fmt.Errorf("start the vault plugin: %w", err)
	}
	if p.Manifest.Kind != "vault" {
		_ = p.Stop()
		return nil, fmt.Errorf("vault_plugin %q is a plugin of kind %s, not a vault", s.VaultPlugin, p.Manifest.Kind)
	}
	return &brokerVault{plugin: p, vault: vaultv1.NewVaultClient(p.Conn)}, nil
}

// close stops the vault plugin; a nil vault has none to stop.
func (v *brokerVault) close() {
	if v != nil {
		_ = v.plugin.Stop()
	}
}

func (v *brokerVault) secret(ctx context.Context, name string) (string, error) {
	r, err := v.vault.ReadSecret(ctx, &vaultv1.ReadSecretRequest{Name: name})
	if err != nil {
		return "", fmt.Errorf("read secret %s from the vault: %w", name, err)
	}
	return r.GetValue(), nil
}

// answerSigner opens the key the broker signs answers with: from
// answer_key_file, or else from the vault's secret answer_key, its seed
// in base64.
func answerSigner(ctx context.Context, s config.Settings, v *brokerVault) (*answer.Signer, error) {
	if s.AnswerKeyFile != "" || v == nil {
		return answer.LoadKeyFile(s.AnswerKeyFile)
	}
	b64, err := v.secret(ctx, "answer_key")
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(b64)
	defer clear(seed)
	if err != nil {
		return nil, fmt.Errorf("the vault's answer_key is not base64")
	}
	return answer.NewSigner(seed)
}
