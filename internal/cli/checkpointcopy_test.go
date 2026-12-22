package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A checkpoint copy file that cannot work stops the server as a usage
// error before anything opens, in either mode; one whose bucket cannot be
// reached stops a local server before it listens.
func TestRunServerChecksTheCheckpointCopy(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "s3-secret")
	if err := os.WriteFile(secret, []byte("very-secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	bad := write("bad-copy.json", `{"bucket": "b"}`)
	unreachable := write("copy.json", `{"endpoint": "http://127.0.0.1:1", "region": "us-east-1", "bucket": "b",
		"access_key_id": "id", "secret_access_key_file": "`+secret+`", "lock_days": 30}`)
	local := func(copyFile string) string {
		return write("local-"+filepath.Base(copyFile), `{"mode": "local", "data_dir": "`+filepath.Join(dir, "data")+
			`", "checkpoint_copy_file": "`+copyFile+`"}`)
	}
	cluster := clusterSettings(t, "https://127.0.0.1:1")
	b, err := os.ReadFile(cluster)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"mode": "cluster",`), []byte(`"mode": "cluster", "checkpoint_copy_file": "`+bad+`",`), 1)
	if err := os.WriteFile(cluster, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		settings string
		code     int
		says     string
	}{
		"a bad file, local":     {local(bad), 2, "bad-copy.json"},
		"a bad file, cluster":   {cluster, 2, "bad-copy.json"},
		"no bucket, local mode": {local(unreachable), 1, "copied to"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"server", "--config", tc.settings}
			if !strings.Contains(name, "cluster") {
				args = append(args, "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "")
			}
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != tc.code {
				t.Errorf("exit %d, want %d:\n%s", code, tc.code, stderr.String())
			}
			out := stderr.String()
			if !strings.Contains(out, tc.says) || strings.Contains(out, `"msg":"listening"`) || strings.Contains(out, "very-secret-key") {
				t.Errorf("stderr does not say %q, shows the secret, or the server listened:\n%s", tc.says, out)
			}
		})
	}
}
