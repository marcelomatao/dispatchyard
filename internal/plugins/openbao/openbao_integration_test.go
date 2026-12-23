//go:build integration && linux

package openbao_test

import (
	"context"
	"log/slog"
	"os"
	"testing"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/contract"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao/baotest"
)

// startPlugin starts the built plugin through the plugin host.
func startPlugin(t *testing.T, o *baotest.Bao) vaultv1.VaultClient {
	t.Helper()
	_, a := o.Install(t)
	h := &plugins.Host{Dir: baotest.PluginsDir(t), Approvals: a, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	p, err := h.Start(t.Context(), "openbao")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return vaultv1.NewVaultClient(p.Conn)
}

// A key works once unwrapped, unwraps only once, and stops working when
// its lease ends and the broker revokes it.
func TestIntegrationAKeyStopsWorkingWhenItsLeaseEnds(t *testing.T) {
	o := baotest.New(t, nil)
	v := startPlugin(t, o)
	r, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{LeaseId: "l1", Account: baotest.Account, UnwrapWithinSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	user, pass, err := o.Unwrap(t.Context(), r.GetWrapped())
	if err != nil {
		t.Fatal(err)
	}
	if !o.Connects(t, user, pass) {
		t.Fatal("the key does not work while its lease runs")
	}
	if _, _, err := o.Unwrap(t.Context(), r.GetWrapped()); err == nil {
		t.Error("the wrapped key unwrapped twice")
	}
	if _, err := v.RevokeKey(t.Context(), &vaultv1.RevokeKeyRequest{KeyId: r.GetKeyId()}); err != nil {
		t.Fatal(err)
	}
	if o.Connects(t, user, pass) {
		t.Error("the key still works after its lease ended")
	}
}

func TestIntegrationTheBrokersSecretsComeFromOpenBao(t *testing.T) {
	o := baotest.New(t, map[string]string{"postgres_password": "pg-pass"})
	v := startPlugin(t, o)
	r, err := v.ReadSecret(t.Context(), &vaultv1.ReadSecretRequest{Name: "postgres_password"})
	if err != nil || r.GetValue() != "pg-pass" {
		t.Fatalf("ReadSecret = %v, %v", r, err)
	}
	if _, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "other"}); err == nil {
		t.Error("a key for an account with no engine")
	}
}

// The plugin passes the contract every vault plugin must pass.
func TestIntegrationOpenBaoPassesTheVaultContract(t *testing.T) {
	o := baotest.New(t, nil)
	_, a := o.Install(t)
	h := &plugins.Host{Dir: baotest.PluginsDir(t), Approvals: a, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	p, err := h.Start(t.Context(), "openbao")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	type login struct{ user, pass string }
	contract.Vault(t, p.Conn, baotest.Account, &contract.KeyUse{
		Unwrap: func(ctx context.Context, wrapped string) (any, error) {
			user, pass, err := o.Unwrap(ctx, wrapped)
			return login{user, pass}, err
		},
		Works: func(t *testing.T, key any) bool { l := key.(login); return o.Connects(t, l.user, l.pass) },
	})
}
