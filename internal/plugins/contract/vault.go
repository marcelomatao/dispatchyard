package contract

import (
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
)

// Vault checks the vault protocol's promises against a vault plugin
// granted a model account named account:
//   - a key for the account comes wrapped, with an id and a time it stops
//     working, which is later than now;
//   - a key for an account the vault has no engine for is NotFound;
//   - a key it issued can be revoked, and an id that is not one of its
//     keys is InvalidArgument;
//   - a secret's name that is not one is InvalidArgument.
func Vault(t *testing.T, conn grpc.ClientConnInterface, account string) {
	t.Helper()
	describes(t, conn, "vault")
	v := vaultv1.NewVaultClient(conn)
	k, err := v.IssueKey(ctx(t), &vaultv1.IssueKeyRequest{LeaseId: "lse_CONTRACT1", Account: account, UnwrapWithinSeconds: 60})
	if err != nil || k.GetWrapped() == "" || k.GetKeyId() == "" || !k.GetExpiresAt().AsTime().After(time.Now()) {
		t.Fatalf("IssueKey = %v, %v; want a wrap, an id and a time ahead", k, err)
	}
	_, err = v.IssueKey(ctx(t), &vaultv1.IssueKeyRequest{LeaseId: "lse_CONTRACT1", Account: "no-such-account"})
	refused(t, "a key for an account with no engine", err, codes.NotFound)
	if _, err := v.RevokeKey(ctx(t), &vaultv1.RevokeKeyRequest{KeyId: k.GetKeyId()}); err != nil {
		t.Errorf("RevokeKey of a key it issued: %v", err)
	}
	_, err = v.RevokeKey(ctx(t), &vaultv1.RevokeKeyRequest{KeyId: "sys/not-a-key"})
	refused(t, "a revoke of what is not one of its keys", err, codes.InvalidArgument)
	_, err = v.ReadSecret(ctx(t), &vaultv1.ReadSecretRequest{Name: "../not-a-name"})
	refused(t, "a secret's name that is a path", err, codes.InvalidArgument)
}
