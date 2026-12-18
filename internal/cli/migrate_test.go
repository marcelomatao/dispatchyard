package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// migrate needs the schema, the app role and the owner's DSN from the
// environment or a private file, never a flag; anything else is a usage
// error, before any connection.
func TestRunMigrateUsageErrors(t *testing.T) {
	open := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(open, []byte("postgres://owner:pw@db.example.invalid/dy"), 0o644); err != nil { //nolint:gosec // a file group may read, on purpose
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		env  string
		want string
	}{
		{"no schema", []string{"--app-role", "dy_app"}, "postgres://db.example.invalid/dy", "--postgres-schema"},
		{"no app role", []string{"--postgres-schema", "dy"}, "postgres://db.example.invalid/dy", "--app-role"},
		{"no DSN", []string{"--postgres-schema", "dy", "--app-role", "dy_app"}, "", "DISPATCHYARD_POSTGRES_DSN"},
		{"a bad schema", []string{"--postgres-schema", "Dy", "--app-role", "dy_app"}, "postgres://db.example.invalid/dy", "--postgres-schema"},
		{"an argument", []string{"--postgres-schema", "dy", "--app-role", "dy_app", "now"}, "postgres://db.example.invalid/dy", "now"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(dsnEnv, tc.env)
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), append([]string{"migrate"}, tc.args...), "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr does not name %s:\n%s", tc.want, stderr.String())
			}
		})
	}
	t.Run("a DSN file others may read", func(t *testing.T) {
		t.Setenv(dsnEnv, "")
		var stdout, stderr bytes.Buffer
		args := []string{"migrate", "--postgres-schema", "dy", "--app-role", "dy_app", "--postgres-dsn-file", open}
		if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 1 {
			t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "chmod 600") || strings.Contains(stderr.String(), "pw@") {
			t.Errorf("stderr does not refuse the file, or shows the DSN:\n%s", stderr.String())
		}
	})
}

func TestRunMigrateHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"migrate", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"owner", "app role", "-postgres-schema", "-app-role"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("migrate help does not mention %s:\n%s", want, stderr.String())
		}
	}
	stdout.Reset()
	if code := Run(t.Context(), []string{"help"}, "dev", &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "migrate") {
		t.Errorf("the usage does not list migrate:\n%s", stdout.String())
	}
}
