package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// env returns a getenv over vars.
func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// tokenFile writes content to a new file with mode perm and returns its path.
func tokenFile(t *testing.T, content string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgentTokenFromFile(t *testing.T) {
	path := tokenFile(t, "file-token-value\n", 0o600)
	got, err := AgentToken(env(map[string]string{EnvAgentTokenFile: path}))
	if err != nil || got != "file-token-value" {
		t.Fatalf("AgentToken = %q, %v, want the file's token", got, err)
	}
	// Read-only for the owner is fine too.
	path = tokenFile(t, "read-only", 0o400)
	got, err = AgentToken(env(map[string]string{EnvAgentTokenFile: path}))
	if err != nil || got != "read-only" {
		t.Fatalf("AgentToken = %q, %v, want the file's token", got, err)
	}
}

func TestAgentTokenFromVariable(t *testing.T) {
	got, err := AgentToken(env(map[string]string{EnvAgentToken: "env-token-value"}))
	if err != nil || got != "env-token-value" {
		t.Fatalf("AgentToken = %q, %v, want the variable's token", got, err)
	}
}

func TestAgentTokenRefusals(t *testing.T) {
	const secret = "s3cret-token-value"
	tests := []struct {
		name string
		vars func(t *testing.T) map[string]string
		want error
	}{
		{
			name: "nothing set",
			vars: func(*testing.T) map[string]string { return nil },
			want: ErrNoAgentToken,
		},
		{
			name: "both empty",
			vars: func(*testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: "", EnvAgentToken: ""}
			},
			want: ErrNoAgentToken,
		},
		{
			name: "both set",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, secret, 0o600), EnvAgentToken: secret}
			},
			want: ErrTwoAgentTokens,
		},
		{
			name: "file readable by group",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, secret, 0o640)}
			},
			want: ErrUnsafeTokenFile,
		},
		{
			name: "file readable by others",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, secret, 0o604)}
			},
			want: ErrUnsafeTokenFile,
		},
		{
			name: "file writable by group",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, secret, 0o620)}
			},
			want: ErrUnsafeTokenFile,
		},
		{
			name: "empty file",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, " \n", 0o600)}
			},
			want: ErrBadTokenFile,
		},
		{
			name: "file too long",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: tokenFile(t, strings.Repeat("x", maxTokenBytes+1), 0o600)}
			},
			want: ErrBadTokenFile,
		},
		{
			name: "missing file",
			vars: func(t *testing.T) map[string]string {
				return map[string]string{EnvAgentTokenFile: filepath.Join(t.TempDir(), "none")}
			},
			want: os.ErrNotExist,
		},
		{
			name: "a directory",
			vars: func(t *testing.T) map[string]string {
				dir := filepath.Join(t.TempDir(), "dir")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				return map[string]string{EnvAgentTokenFile: dir}
			},
			want: ErrBadTokenFile,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := AgentToken(env(tt.vars(t)))
			if !errors.Is(err, tt.want) {
				t.Fatalf("AgentToken = %q, %v, want %v", got, err, tt.want)
			}
			if got != "" {
				t.Errorf("AgentToken returned a token with its error: %q", got)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the token: %v", err)
			}
		})
	}
}
