package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// The first start makes the master key and the key store in the data dir,
// for its owner only; a later start opens what the first one sealed.
func TestOpenLocalKeysMakesThenReusesTheKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := openLocalKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := first.Encrypt(t.Context(), "local", "r", []byte("the plan"), []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(dir, "master.key"): 0o600,
		filepath.Join(dir, "keys"):       0o700,
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v; want %v", path, info.Mode().Perm(), err, want)
		}
	}

	again, err := openLocalKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Decrypt(t.Context(), "local", "r", sealed, []byte("b"))
	if err != nil || string(got) != "the plan" {
		t.Errorf("decrypt after a restart = %q, %v", got, err)
	}
}

func TestOpenLocalKeysWithNoDataDir(t *testing.T) {
	k, err := openLocalKeys("")
	if err != nil || k != nil {
		t.Errorf("openLocalKeys(\"\") = %v, %v; want nothing", k, err)
	}
}

// A master key others may read stops the server before it listens.
func TestRunServerRefusesAMasterKeyOthersMayRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "master.key"), bytes.Repeat([]byte{1}, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openLocalKeys(dir); !errors.Is(err, sealing.ErrKeyFileMode) {
		t.Errorf("openLocalKeys: %v, want ErrKeyFileMode", err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"server", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
		"--metrics-addr", "", "--data-dir", dir}
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "master key") {
		t.Errorf("stderr does not name the master key:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), `"msg":"listening"`) {
		t.Errorf("the server listened without its keys:\n%s", stderr.String())
	}
}

// The first start makes the answer signing key in the data dir, for its
// owner only; a later start signs with the same key.
func TestOpenLocalAnswerKeyMakesThenReusesTheKey(t *testing.T) {
	dir := t.TempDir()
	first, err := openLocalAnswerKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "answer.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("answer.key: %v, %v; want mode 0600", info, err)
	}
	again, err := openLocalAnswerKey(dir)
	if err != nil || again.KeyID() != first.KeyID() {
		t.Errorf("after a restart: %v, %v; want key %s", again, err, first.KeyID())
	}
	if k, err := openLocalAnswerKey(""); k != nil || err != nil {
		t.Errorf("openLocalAnswerKey(\"\") = %v, %v; want nothing", k, err)
	}
}

// An answer key others may read stops the server before it listens.
func TestRunServerRefusesAnAnswerKeyOthersMayRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "answer.key"), bytes.Repeat([]byte{1}, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openLocalAnswerKey(dir); !errors.Is(err, answer.ErrKeyFileMode) {
		t.Errorf("openLocalAnswerKey: %v, want ErrKeyFileMode", err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"server", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
		"--metrics-addr", "", "--data-dir", dir}
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "answer") || strings.Contains(stderr.String(), `"msg":"listening"`) {
		t.Errorf("the server did not stop on the answer key:\n%s", stderr.String())
	}
}
