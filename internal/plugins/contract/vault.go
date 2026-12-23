package contract

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
)

// KeyUse lets a vault suite use the keys a vault issues, which only the
// test of that vault knows how to: Unwrap trades a wrap for its key, at
// the vault, and Works says whether a key opens its account.
type KeyUse struct {
	Unwrap func(ctx context.Context, wrapped string) (key any, err error)
	Works  func(t *testing.T, key any) bool
}

// Vault checks the vault protocol's promises against a vault plugin
// granted a model account named account:
//   - a key for the account comes wrapped, with an id and a time it stops
//     working, which is later than now;
//   - a key for an account the vault has no engine for is NotFound;
//   - a key it issued can be revoked, and an id that is not one of its
//     keys is InvalidArgument;
//   - a secret's name that is not one is InvalidArgument;
//   - with use given, a key's wrap unwraps once, to a key that works
//     until it is revoked.
func Vault(t *testing.T, conn grpc.ClientConnInterface, account string, use *KeyUse) {
	t.Helper()
	describes(t, conn, "vault")
	v := vaultv1.NewVaultClient(conn)
	k, err := v.IssueKey(ctx(t), &vaultv1.IssueKeyRequest{LeaseId: "lse_CONTRACT1", Account: account, UnwrapWithinSeconds: 60})
	if err != nil || k.GetWrapped() == "" || k.GetKeyId() == "" || !k.GetExpiresAt().AsTime().After(time.Now()) {
		t.Fatalf("IssueKey = %v, %v; want a wrap, an id and a time ahead", k, err)
	}
	var key any
	if use != nil {
		if key, err = use.Unwrap(ctx(t), k.GetWrapped()); err != nil {
			t.Fatalf("unwrap a key's wrap: %v", err)
		}
		if !use.Works(t, key) {
			t.Error("a key that was just issued does not work")
		}
		if _, err := use.Unwrap(ctx(t), k.GetWrapped()); err == nil {
			t.Error("a key's wrap unwrapped twice")
		}
	}
	_, err = v.IssueKey(ctx(t), &vaultv1.IssueKeyRequest{LeaseId: "lse_CONTRACT1", Account: "no-such-account"})
	refused(t, "a key for an account with no engine", err, codes.NotFound)
	if _, err := v.RevokeKey(ctx(t), &vaultv1.RevokeKeyRequest{KeyId: k.GetKeyId()}); err != nil {
		t.Errorf("RevokeKey of a key it issued: %v", err)
	} else if use != nil && use.Works(t, key) {
		t.Error("a revoked key still works")
	}
	_, err = v.RevokeKey(ctx(t), &vaultv1.RevokeKeyRequest{KeyId: "sys/not-a-key"})
	refused(t, "a revoke of what is not one of its keys", err, codes.InvalidArgument)
	_, err = v.ReadSecret(ctx(t), &vaultv1.ReadSecretRequest{Name: "../not-a-name"})
	refused(t, "a secret's name that is a path", err, codes.InvalidArgument)
}
