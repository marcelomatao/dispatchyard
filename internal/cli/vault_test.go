package cli

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
)

// secretsVault answers ReadSecret from a map.
type secretsVault struct {
	vaultv1.VaultClient
	secrets map[string]string
}

func (v secretsVault) ReadSecret(_ context.Context, r *vaultv1.ReadSecretRequest, _ ...grpc.CallOption) (*vaultv1.ReadSecretResponse, error) {
	s, ok := v.secrets[r.GetName()]
	if !ok {
		return nil, errors.New("no such secret")
	}
	return &vaultv1.ReadSecretResponse{Value: s}, nil
}

// The answer key comes from its file when one is named, and else from
// the vault.
func TestAnswerSigner(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 7
	want, err := answer.NewSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	v := &brokerVault{vault: secretsVault{secrets: map[string]string{
		"answer_key": base64.StdEncoding.EncodeToString(seed)}}}
	got, err := answerSigner(t.Context(), config.Settings{}, v)
	if err != nil || got.KeyID() != want.KeyID() {
		t.Fatalf("from the vault: %v, %v", got, err)
	}
	file := filepath.Join(t.TempDir(), "answer.key")
	fromFile, err := answer.GenerateKeyFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got, err = answerSigner(t.Context(), config.Settings{AnswerKeyFile: file}, v)
	if err != nil || got.KeyID() != fromFile.KeyID() {
		t.Errorf("with a file: %v, %v, want the file's key", got, err)
	}
	for name, secrets := range map[string]map[string]string{
		"no secret":    {},
		"not base64":   {"answer_key": "not base64!"},
		"a short seed": {"answer_key": base64.StdEncoding.EncodeToString(seed[:16])},
	} {
		if _, err := answerSigner(t.Context(), config.Settings{}, &brokerVault{vault: secretsVault{secrets: secrets}}); err == nil {
			t.Errorf("%s: a signer", name)
		}
	}
}

// keysVault issues one key and records what it was asked.
type keysVault struct {
	vaultv1.VaultClient
	issue   *vaultv1.IssueKeyRequest
	revoked string
	answer  *vaultv1.IssueKeyResponse
}

func (v *keysVault) IssueKey(_ context.Context, r *vaultv1.IssueKeyRequest, _ ...grpc.CallOption) (*vaultv1.IssueKeyResponse, error) {
	v.issue = r
	return v.answer, nil
}

func (v *keysVault) RevokeKey(_ context.Context, r *vaultv1.RevokeKeyRequest, _ ...grpc.CallOption) (*vaultv1.RevokeKeyResponse, error) {
	v.revoked = r.GetKeyId() + " of " + r.GetCustomer() + "/" + r.GetAccount()
	return &vaultv1.RevokeKeyResponse{}, nil
}

// The broker asks the vault plugin for a model call's key, wrapped, and
// revokes it by its id; an answer with no wrap or no id is refused.
func TestBrokerVaultIssuesAndRevokesKeys(t *testing.T) {
	expires := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	kv := &keysVault{answer: &vaultv1.IssueKeyResponse{Wrapped: "s.wrap", KeyId: "db/creds/step/k1",
		ExpiresAt: timestamppb.New(expires)}}
	v := &brokerVault{vault: kv}
	got, err := v.IssueKey(t.Context(), "acme", "lse_1", "pg", 2*time.Minute)
	if err != nil || got.Wrapped != "s.wrap" || got.Key.ID != "db/creds/step/k1" || !got.Key.ExpiresAt.Equal(expires) {
		t.Fatalf("issued %+v, %v", got, err)
	}
	if kv.issue.GetLeaseId() != "lse_1" || kv.issue.GetCustomer() != "acme" || kv.issue.GetAccount() != "pg" || kv.issue.GetUnwrapWithinSeconds() != 120 {
		t.Errorf("asked %v", kv.issue)
	}
	if err := v.RevokeKey(t.Context(), "acme", "pg", "db/creds/step/k1"); err != nil || kv.revoked != "db/creds/step/k1 of acme/pg" {
		t.Errorf("revoked %q, %v", kv.revoked, err)
	}
	kv.answer = &vaultv1.IssueKeyResponse{KeyId: "db/creds/step/k2"}
	if _, err := v.IssueKey(t.Context(), "acme", "lse_2", "pg", time.Minute); err == nil {
		t.Error("an answer with no wrap was taken")
	}
}
