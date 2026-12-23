package cli

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"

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
