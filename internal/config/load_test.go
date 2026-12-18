package config

import (
	"errors"
	"io/fs"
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
		"public_url": "https://dispatchyard.example.test"
	}`
)

// clusterEnv is a complete, safe cluster configuration in the environment.
var clusterEnv = []string{
	"DISPATCHYARD_MODE=cluster",
	"DISPATCHYARD_POSTGRES_DSN=postgres://broker:pw@db.example.test/dy",
	"DISPATCHYARD_LISTEN=:8443",
	"DISPATCHYARD_TLS_CERT_FILE=/etc/dy/tls.crt",
	"DISPATCHYARD_TLS_KEY_FILE=/etc/dy/tls.key",
	"DISPATCHYARD_OIDC_ISSUER=https://id.example.test",
	"DISPATCHYARD_OIDC_CLIENT_ID=dispatchyard",
	"DISPATCHYARD_PUBLIC_URL=https://dispatchyard.example.test",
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
			name: "a value may hold an equals sign",
			file: clusterJSON,
			env:  []string{"DISPATCHYARD_POSTGRES_DSN=host=db user=broker sslmode=verify-full"},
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
