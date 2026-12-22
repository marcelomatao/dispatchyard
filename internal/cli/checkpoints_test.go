package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The first start makes the checkpoint key in the data dir, its private
// half for its owner only, and the checkpoint folder; a later start signs
// with the same key, which log verify trusts by its public half.
func TestOpenLocalCheckpointsMakesThenReusesTheKey(t *testing.T) {
	dir := t.TempDir()
	first, err := openLocalCheckpoints(dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(dir, "checkpoint.key"): 0o600,
		filepath.Join(dir, "checkpoint.pub"): 0o644,
		filepath.Join(dir, "checkpoints"):    0o700 | os.ModeDir,
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode()&(os.ModeDir|os.ModePerm) != want {
			t.Errorf("%s: %v, %v; want mode %v", path, info, err, want)
		}
	}
	again, err := openLocalCheckpoints(dir)
	if err != nil || again.Signer == nil || !again.Signer.PublicKey().Equal(first.Signer.PublicKey()) {
		t.Fatalf("after a restart: %+v, %v; want the same key", again, err)
	}
	v, err := checkpoint.LoadVerifier(dir, "checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := again.Signer.Sign("local", eventlog.Anchor{Seq: 1}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(cp); err != nil {
		t.Errorf("checkpoint.pub does not verify the key's checkpoints: %v", err)
	}
	if err := again.Store.Append(t.Context(), cp); err != nil {
		t.Errorf("the checkpoint store: %v", err)
	}
	if c, err := openLocalCheckpoints(""); c.Signer != nil || c.Store != nil || err != nil {
		t.Errorf("openLocalCheckpoints(\"\") = %+v, %v; want nothing", c, err)
	}
}

// A checkpoint key others may read stops the server before it listens.
func TestRunServerRefusesACheckpointKeyOthersMayRead(t *testing.T) {
	dir := t.TempDir()
	if _, err := checkpoint.GenerateKey(dir, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "checkpoint.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openLocalCheckpoints(dir); !errors.Is(err, checkpoint.ErrKeyFileMode) {
		t.Errorf("openLocalCheckpoints: %v, want ErrKeyFileMode", err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"server", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
		"--metrics-addr", "", "--data-dir", dir}
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "checkpoint") || strings.Contains(stderr.String(), `"msg":"listening"`) {
		t.Errorf("the server did not stop on the checkpoint key:\n%s", stderr.String())
	}
}

// A cluster stops before it serves without its checkpoint key, which it
// never makes, or with one others may read.
func TestRunServerClusterNeedsItsCheckpointKey(t *testing.T) {
	for name, change := range map[string]func(key string) error{
		"no checkpoint key":            os.Remove,
		"a checkpoint key others read": func(key string) error { return os.Chmod(key, 0o640) },
	} {
		t.Run(name, func(t *testing.T) {
			path := clusterSettings(t, "https://127.0.0.1:1")
			key := filepath.Join(filepath.Dir(path), "checkpoint.key")
			if err := change(key); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "checkpoint") {
				t.Errorf("stderr does not name the checkpoint key:\n%s", stderr.String())
			}
			if _, err := os.Stat(key); name == "no checkpoint key" && !os.IsNotExist(err) {
				t.Errorf("the server made a checkpoint key: %v", err)
			}
		})
	}
}
