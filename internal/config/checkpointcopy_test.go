package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// copyFile writes a checkpoint copy file of body, with a secret key file
// beside it of mode perm, and returns its path.
func copyFile(t *testing.T, body string, perm os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	secret := filepath.Join(dir, "s3-secret")
	if err := os.WriteFile(secret, []byte("very-secret-key\n"), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, perm); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "checkpoint-copy.json")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "SECRET", secret)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const goodCopy = `{"endpoint": "https://s3.example.test", "region": "eu-west-1", "bucket": "dy-checkpoints",
	"access_key_id": "AKIDEXAMPLE", "secret_access_key_file": "SECRET", "lock_days": 400}`

func TestLoadCheckpointCopy(t *testing.T) {
	if _, ok, err := LoadCheckpointCopy(""); ok || err != nil {
		t.Errorf("no file: %v, %v; want no copy", ok, err)
	}
	o, ok, err := LoadCheckpointCopy(copyFile(t, goodCopy, 0o600))
	if err != nil || !ok {
		t.Fatalf("LoadCheckpointCopy: %v", err)
	}
	if o.Endpoint != "https://s3.example.test" || o.Region != "eu-west-1" || o.Bucket != "dy-checkpoints" ||
		o.AccessKeyID != "AKIDEXAMPLE" || o.SecretAccessKey != "very-secret-key" || o.Lock != 400*24*time.Hour {
		t.Errorf("options = %+v", o)
	}
	local := strings.Replace(goodCopy, "https://s3.example.test", "http://127.0.0.1:7070", 1)
	if _, _, err := LoadCheckpointCopy(copyFile(t, local, 0o600)); err != nil {
		t.Errorf("a store on loopback over http: %v", err)
	}
}

func TestLoadCheckpointCopyRefuses(t *testing.T) {
	cases := map[string]struct {
		body string
		perm os.FileMode
		want error
	}{
		"an unknown key":        {strings.Replace(goodCopy, `"region"`, `"zone": "a", "region"`, 1), 0o600, ErrInvalid},
		"no bucket":             {strings.Replace(goodCopy, `"dy-checkpoints"`, `""`, 1), 0o600, ErrInvalid},
		"no lock":               {strings.Replace(goodCopy, `400`, `0`, 1), 0o600, ErrInvalid},
		"too long a lock":       {strings.Replace(goodCopy, `400`, `40000`, 1), 0o600, ErrInvalid},
		"http over the network": {strings.Replace(goodCopy, "https://", "http://", 1), 0o600, ErrUnsafe},
		"a path in the URL":     {strings.Replace(goodCopy, "s3.example.test", "s3.example.test/bucket", 1), 0o600, ErrInvalid},
		"a secret others read":  {goodCopy, 0o644, ErrUnsafe},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := LoadCheckpointCopy(copyFile(t, tc.body, tc.perm))
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "very-secret-key") {
				t.Errorf("the error shows the secret: %v", err)
			}
		})
	}
}
