package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	localJSON   = `{"mode": "local", "data_dir": "/var/lib/dy"}`
	clusterJSON = `{
		"mode": "cluster",
		"postgres_dsn": "postgres://broker:pw@db.example.test/dy",
		"listen": ":8443",
		"tls_cert_file": "/etc/dy/tls.crt",
		"tls_key_file": "/etc/dy/tls.key",
		"oidc_issuer": "https://id.example.test",
		"oidc_client_id": "dispatchyard",
		"public_url": "https://dispatchyard.example.test",
		"roles_file": "/etc/dy/roles.json",
		"mcp_resource": "https://dispatchyard.example.test/mcp",
		"agent_auth_servers": "https://auth.example.test",
		"agents_file": "/etc/dy/agents.json",
		"postgres_schema": "dispatchyard",
		"master_key_file": "/etc/dy/master.key",
		"answer_key_file": "/etc/dy/answer.key",
		"keys_dir": "/var/lib/dy/keys",
		"checkpoint_key_file": "/etc/dy/checkpoint.key",
		"checkpoint_dir": "/var/lib/dy/checkpoints"
	}`
)

// secretEnv sets the client secret, which the file may not hold. The value
// is a placeholder, not a real secret.
const secretEnv = "DISPATCHYARD_OIDC_CLIENT_SECRET=test-client-secret"

// clusterEnv is a complete, safe cluster configuration in the environment.
var clusterEnv = []string{
	secretEnv,
	"DISPATCHYARD_MODE=cluster",
	"DISPATCHYARD_POSTGRES_DSN=postgres://broker:pw@db.example.test/dy",
	"DISPATCHYARD_LISTEN=:8443",
	"DISPATCHYARD_TLS_CERT_FILE=/etc/dy/tls.crt",
	"DISPATCHYARD_TLS_KEY_FILE=/etc/dy/tls.key",
	"DISPATCHYARD_OIDC_ISSUER=https://id.example.test",
	"DISPATCHYARD_OIDC_CLIENT_ID=dispatchyard",
	"DISPATCHYARD_PUBLIC_URL=https://dispatchyard.example.test",
	"DISPATCHYARD_ROLES_FILE=/etc/dy/roles.json",
	"DISPATCHYARD_MCP_RESOURCE=https://dispatchyard.example.test/mcp",
	"DISPATCHYARD_AGENT_AUTH_SERVERS=https://auth.example.test",
	"DISPATCHYARD_AGENTS_FILE=/etc/dy/agents.json",
	"DISPATCHYARD_POSTGRES_SCHEMA=dispatchyard",
	"DISPATCHYARD_MASTER_KEY_FILE=/etc/dy/master.key",
	"DISPATCHYARD_ANSWER_KEY_FILE=/etc/dy/answer.key",
	"DISPATCHYARD_KEYS_DIR=/var/lib/dy/keys",
	"DISPATCHYARD_CHECKPOINT_KEY_FILE=/etc/dy/checkpoint.key",
	"DISPATCHYARD_CHECKPOINT_DIR=/var/lib/dy/checkpoints",
}

var wantCluster = Settings{
	Mode:         ModeCluster,
	PostgresDSN:  "postgres://broker:pw@db.example.test/dy",
	Listen:       ":8443",
	TLSCertFile:  "/etc/dy/tls.crt",
	TLSKeyFile:   "/etc/dy/tls.key",
	OIDCIssuer:   "https://id.example.test",
	OIDCClientID: "dispatchyard",
	PublicURL:    "https://dispatchyard.example.test",
	RolesFile:    "/etc/dy/roles.json",

	MCPResource:      "https://dispatchyard.example.test/mcp",
	AgentAuthServers: "https://auth.example.test",
	AgentsFile:       "/etc/dy/agents.json",

	PostgresSchema: "dispatchyard",
	MasterKeyFile:  "/etc/dy/master.key",
	AnswerKeyFile:  "/etc/dy/answer.key",
	KeysDir:        "/var/lib/dy/keys",

	CheckpointKeyFile: "/etc/dy/checkpoint.key",
	CheckpointDir:     "/var/lib/dy/checkpoints",

	OIDCClientSecret: "test-client-secret",
}

func TestLoadAccepts(t *testing.T) {
	tests := []struct {
		name string
		file string // file contents; "" means no file
		env  []string
		want Settings
	}{
		{
			name: "local from the file",
			file: localJSON,
			want: Settings{Mode: ModeLocal, DataDir: "/var/lib/dy"},
		},
		{
			name: "cluster from the file",
			file: clusterJSON,
			env:  []string{secretEnv},
			want: wantCluster,
		},
		{
			name: "cluster from the environment, no file",
			env:  clusterEnv,
			want: wantCluster,
		},
		{
			name: "the environment overrides the file",
			file: localJSON,
			env:  []string{"DISPATCHYARD_DATA_DIR=/srv/dy"},
			want: Settings{Mode: ModeLocal, DataDir: "/srv/dy"},
		},
		{
			name: "an empty variable clears the file's value",
			file: `{"mode": "local", "data_dir": "/var/lib/dy"}`,
			env:  append([]string{"DISPATCHYARD_DATA_DIR="}, clusterEnv...),
			want: wantCluster,
		},
		{
			name: "other variables are ignored",
			file: localJSON,
			env: []string{
				"PATH=/usr/bin", "HOME=/home/x", "DISPATCHYARD=1", "XDISPATCHYARD_MODE=cluster",
				"dispatchyard_mode=cluster", "NOEQUALS", "",
			},
			want: Settings{Mode: ModeLocal, DataDir: "/var/lib/dy"},
		},
		{
			name: "the test suite's variables are ignored",
			file: localJSON,
			env:  []string{"DISPATCHYARD_TEST_POSTGRES_DSN=postgres://x"},
			want: Settings{Mode: ModeLocal, DataDir: "/var/lib/dy"},
		},
		{
			name: "the command line's variables are ignored",
			file: localJSON,
			env:  []string{"DISPATCHYARD_HOME=/home/x/dy", "DISPATCHYARD_SOCKET=/run/dy/admin.sock"},
			want: Settings{Mode: ModeLocal, DataDir: "/var/lib/dy"},
		},
		{
			name: "a value may hold an equals sign",
			file: clusterJSON,
			env:  []string{secretEnv, "DISPATCHYARD_POSTGRES_DSN=host=db user=broker sslmode=verify-full"},
			want: with(wantCluster, func(s *Settings) {
				s.PostgresDSN = "host=db user=broker sslmode=verify-full"
			}),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load(writeFile(t, tc.file), tc.env)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Load() =\n %+v\nwant\n %+v", got, tc.want)
			}
		})
	}
}

func TestLoadRefuses(t *testing.T) {
	tests := []struct {
		name       string
		file       string
		env        []string
		wantErr    error
		wantMsg    []string
		notWantMsg []string
	}{
		// The file.
		{
			name:    "unknown key in the file",
			file:    `{"mode": "local", "data_dir": "/d", "tls_cert": "/c"}`,
			wantErr: ErrInvalid,
			wantMsg: []string{`"tls_cert"`},
		},
		{
			name:    "every unknown key in the file is named",
			file:    `{"mode": "local", "data_dir": "/d", "tls_off": true, "insecure": true}`,
			wantErr: ErrInvalid,
			wantMsg: []string{`"insecure"`, `"tls_off"`},
		},
		{
			name:    "a key in the wrong case",
			file:    `{"Mode": "local", "data_dir": "/d"}`,
			wantErr: ErrInvalid,
			wantMsg: []string{`"Mode"`},
		},
		{
			name:    "not JSON",
			file:    `mode = "local"`,
			wantErr: ErrInvalid,
		},
		{
			name:    "a value of the wrong type",
			file:    `{"mode": 5, "data_dir": "/d"}`,
			wantErr: ErrInvalid,
			wantMsg: []string{"mode"},
		},
		{
			name:    "a second JSON value after the first",
			file:    localJSON + `{"listen": ":80"}`,
			wantErr: ErrInvalid,
		},
		{
			name:    "a JSON array",
			file:    `[]`,
			wantErr: ErrInvalid,
		},

		// The environment.
		{
			name:       "unknown variable",
			file:       localJSON,
			env:        []string{"DISPATCHYARD_TLS_CERT=/c"},
			wantErr:    ErrInvalid,
			wantMsg:    []string{"DISPATCHYARD_TLS_CERT", "DISPATCHYARD_TLS_CERT_FILE"},
			notWantMsg: []string{"=/c"},
		},
		{
			name:    "a known name in the wrong case",
			file:    localJSON,
			env:     []string{"DISPATCHYARD_Data_Dir=/x"},
			wantErr: ErrInvalid,
			wantMsg: []string{"DISPATCHYARD_Data_Dir"},
		},
		{
			name:    "every unknown variable is named",
			file:    localJSON,
			env:     []string{"DISPATCHYARD_INSECURE=1", "DISPATCHYARD_TLS_DISABLE=1"},
			wantErr: ErrInvalid,
			wantMsg: []string{"DISPATCHYARD_INSECURE", "DISPATCHYARD_TLS_DISABLE"},
		},
		{
			name:       "an unknown variable's value is not repeated",
			file:       localJSON,
			env:        []string{"DISPATCHYARD_PASSWORD=hunter2"},
			wantErr:    ErrInvalid,
			wantMsg:    []string{"DISPATCHYARD_PASSWORD"},
			notWantMsg: []string{"hunter2"},
		},

		// The result is checked: neither source can make it less safe.
		{
			name:    "the file alone is unsafe",
			file:    `{"mode": "cluster", "postgres_dsn": "postgres://db/dy", "listen": ":8443"}`,
			wantErr: ErrUnsafe,
			wantMsg: []string{"tls_cert_file", "oidc_issuer"},
		},
		{
			name:    "the environment clears TLS",
			file:    clusterJSON,
			env:     []string{"DISPATCHYARD_TLS_CERT_FILE=", "DISPATCHYARD_TLS_KEY_FILE="},
			wantErr: ErrUnsafe,
			wantMsg: []string{"tls_cert_file", "tls_key_file"},
		},
		{
			name:    "the environment turns sign-in to http",
			file:    clusterJSON,
			env:     []string{"DISPATCHYARD_OIDC_ISSUER=http://id.example.test"},
			wantErr: ErrUnsafe,
			wantMsg: []string{"oidc_issuer", "https"},
		},
		{
			name:    "the environment opens a port in local mode",
			file:    localJSON,
			env:     []string{"DISPATCHYARD_LISTEN=0.0.0.0:8443"},
			wantErr: ErrUnsafe,
			wantMsg: []string{"listen"},
		},
		{
			name:    "the environment switches to cluster without TLS or sign-in",
			file:    localJSON,
			env:     []string{"DISPATCHYARD_MODE=cluster", "DISPATCHYARD_DATA_DIR="},
			wantErr: ErrUnsafe,
			wantMsg: []string{"tls_cert_file", "oidc_issuer"},
		},
		{
			name:    "no file and no environment",
			wantErr: ErrInvalid,
			wantMsg: []string{"mode is not set"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load(writeFile(t, tc.file), tc.env)
			if err == nil {
				t.Fatalf("Load() = %+v, want an error", got)
			}
			if got != (Settings{}) {
				t.Errorf("Load() returned %+v with its error, want zero settings", got)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Load() error = %v, want one wrapping %v", err, tc.wantErr)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
			for _, w := range tc.notWantMsg {
				if strings.Contains(err.Error(), w) {
					t.Errorf("error mentions %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nope.json")
	_, err := Load(path, nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load() error = %v, want fs.ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error does not name the file %s: %v", path, err)
	}
}

func TestLoadRefusesHugeFile(t *testing.T) {
	big := `{"mode": "local", "data_dir": "` + strings.Repeat("d", maxFileSize) + `"}`
	_, err := Load(writeFile(t, big), nil)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Load() error = %v, want ErrInvalid", err)
	}
}

// TestEveryFieldHasItsNames checks that each Settings field can be set by its
// JSON name and by the matching environment variable, so the two sources
// never drift from the struct.
func TestEveryFieldHasItsNames(t *testing.T) {
	typ := reflect.TypeFor[Settings]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		key := f.Tag.Get("json")
		if key == "" {
			t.Errorf("field %s has no json name", f.Name)
			continue
		}
		var s Settings
		p, ok := s.fields()[key]
		if !ok {
			t.Errorf("field %s: %q is not in fields()", f.Name, key)
			continue
		}
		*p = "x"
		if got := reflect.ValueOf(s).Field(i).String(); got != "x" {
			t.Errorf("fields()[%q] does not set %s", key, f.Name)
		}

		env := "DISPATCHYARD_" + strings.ToUpper(key)
		_, err := Load("", []string{env + "=x"})
		if err != nil && strings.Contains(err.Error(), "unknown environment variable") {
			t.Errorf("%s is not a known variable: %v", env, err)
		}
	}
	if n := len((&Settings{}).fields()); n != typ.NumField() {
		t.Errorf("fields() has %d names, Settings has %d fields", n, typ.NumField())
	}
}

func TestLoadReadsClientSecretFile(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400} {
		path := writeSecret(t, "  test-client-secret\n", mode)
		got, err := Load(writeFile(t, clusterJSON), []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + path})
		if err != nil {
			t.Fatalf("mode %#o: Load() error = %v", mode, err)
		}
		want := with(wantCluster, func(s *Settings) { s.OIDCClientSecretFile = path })
		if got != want {
			t.Errorf("mode %#o: Load() =\n %+v\nwant\n %+v", mode, got, want)
		}
		if got.OIDCClientSecret.Reveal() != "test-client-secret" {
			t.Errorf("mode %#o: the secret was not read, trimmed, from the file", mode)
		}
	}
}

func TestLoadRefusesClientSecret(t *testing.T) {
	const secret = "test-client-secret-xyzzy"
	tests := []struct {
		name    string
		file    string
		env     func(t *testing.T) []string
		wantErr error
		wantMsg []string
	}{
		{
			name: "a secret file group or others can read",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + writeSecret(t, secret, 0o640)}
			},
			wantErr: ErrUnsafe,
			wantMsg: []string{"oidc_client_secret_file", "0640", "chmod 600"},
		},
		{
			name: "a secret file others can read",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + writeSecret(t, secret, 0o604)}
			},
			wantErr: ErrUnsafe,
			wantMsg: []string{"chmod 600"},
		},
		{
			name: "both a secret file and a secret variable",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{
					"DISPATCHYARD_OIDC_CLIENT_SECRET=" + secret,
					"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + writeSecret(t, secret, 0o600),
				}
			},
			wantErr: ErrInvalid,
			wantMsg: []string{"not both"},
		},
		{
			name:    "the secret in the settings file",
			file:    `{"mode": "cluster", "oidc_client_secret": "` + secret + `"}`,
			env:     func(*testing.T) []string { return nil },
			wantErr: ErrInvalid,
			wantMsg: []string{"oidc_client_secret", "may not be in the settings file", "oidc_client_secret_file"},
		},
		{
			name: "an empty secret file",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + writeSecret(t, " \n", 0o600)}
			},
			wantErr: ErrInvalid,
			wantMsg: []string{"is empty"},
		},
		{
			name: "a huge secret file",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" +
					writeSecret(t, strings.Repeat(secret, 10000), 0o600)}
			},
			wantErr: ErrInvalid,
			wantMsg: []string{"bytes"},
		},
		{
			name: "a directory as the secret file",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + t.TempDir()}
			},
			wantErr: ErrInvalid,
			wantMsg: []string{"not a regular file"},
		},
		{
			name: "a missing secret file",
			file: clusterJSON,
			env: func(t *testing.T) []string {
				return []string{"DISPATCHYARD_OIDC_CLIENT_SECRET_FILE=" + filepath.Join(t.TempDir(), "nope")}
			},
			wantErr: fs.ErrNotExist,
			wantMsg: []string{"oidc_client_secret_file"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load(writeFile(t, tc.file), tc.env(t))
			if err == nil {
				t.Fatalf("Load() = %+v, want an error", got)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Load() error = %v, want one wrapping %v", err, tc.wantErr)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
			if strings.Contains(err.Error(), "xyzzy") {
				t.Errorf("error repeats the secret:\n%v", err)
			}
		})
	}
}

// TestSecretIsNeverShown checks that printing, encoding or logging settings
// never shows the client secret, whatever the verb.
func TestSecretIsNeverShown(t *testing.T) {
	const secret = "test-client-secret-xyzzy"
	s := with(wantCluster, func(s *Settings) { s.OIDCClientSecret = secret })
	var shown []string
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%T %v"} {
		shown = append(shown, fmt.Sprintf(format, s), fmt.Sprintf(format, s.OIDCClientSecret))
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	shown = append(shown, string(b))
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("settings", "secret", s.OIDCClientSecret, "all", s)
	shown = append(shown, logged.String())
	for _, out := range shown {
		if strings.Contains(out, "xyzzy") || strings.Contains(out, "78797a7a79") ||
			strings.Contains(out, "78797A7A79") {
			t.Errorf("the secret is shown: %s", out)
		}
	}
	if s.OIDCClientSecret.Reveal() != secret {
		t.Errorf("Reveal() does not give the secret back")
	}
}

// writeSecret writes contents to a file with the given mode in a temp dir
// and returns its path.
func writeSecret(t *testing.T, contents string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	// Chmod, since the umask may have taken bits off WriteFile's mode.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeFile writes contents to a settings file in a temp dir and returns its
// path, or returns "" for no file when contents is empty.
func writeFile(t *testing.T, contents string) string {
	t.Helper()
	if contents == "" {
		return ""
	}
	path := filepath.Join(t.TempDir(), "dispatchyard.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
