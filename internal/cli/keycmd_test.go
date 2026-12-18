package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// keys checkpoint makes a key pair a broker signs with and a verifier
// trusts, the private half for its owner only, and prints the public key's
// file and fingerprint.
func TestKeysCheckpointMakesAKeyPair(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "dy-prod.key")
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"keys", "checkpoint", "--out", out}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d:\n%s", code, stderr.String())
	}
	for path, want := range map[string]os.FileMode{out: 0o600, filepath.Join(dir, "dy-prod.pub"): 0o644} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %v", path, info, err, want)
		}
	}
	signer, err := checkpoint.LoadSigner(dir, "dy-prod")
	if err != nil {
		t.Fatal(err)
	}
	v, err := checkpoint.LoadVerifier(dir, "dy-prod")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := signer.Sign("acme", eventlog.Anchor{Seq: 1}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(cp); err != nil {
		t.Errorf("the public key does not verify the private key's checkpoint: %v", err)
	}
	sum := sha256.Sum256(signer.PublicKey())
	for _, want := range []string{"dy-prod", filepath.Join(dir, "dy-prod.pub"), "sha256:" + hex.EncodeToString(sum[:])} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output does not show %q:\n%s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "PRIVATE") {
		t.Errorf("output shows the private key:\n%s", stdout.String())
	}
}

func TestKeysCheckpointRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "checkpoint.key")
	if err := os.WriteFile(out, []byte("the old key"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"keys", "checkpoint", "--out", out}, "dev", &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the old key" {
		t.Errorf("the old key file now holds %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "checkpoint.pub")); !os.IsNotExist(err) {
		t.Errorf("a public key file was left: %v", err)
	}
	if !strings.Contains(stderr.String(), "exists") {
		t.Errorf("stderr does not say the file exists:\n%s", stderr.String())
	}
}

func TestKeysCheckpointUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"no command":        {"keys"},
		"unknown key":       {"keys", "answer", "--out", filepath.Join(dir, "a.key")},
		"no --out":          {"keys", "checkpoint"},
		"not named ID.key":  {"keys", "checkpoint", "--out", filepath.Join(dir, "checkpoint.pem")},
		"a bad key id":      {"keys", "checkpoint", "--out", filepath.Join(dir, "bad id.key")},
		"an extra argument": {"keys", "checkpoint", "--out", filepath.Join(dir, "a.key"), "more"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
			}
		})
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("usage errors left files: %v, %v", entries, err)
	}
}
