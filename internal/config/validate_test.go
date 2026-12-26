package config

import (
	"errors"
	"strings"
	"testing"
)

// goodLocal and goodCluster return the smallest settings each mode accepts.
// Each test case changes one or two fields, so the case names the one thing
// that makes it unsafe or invalid.
func goodLocal() Settings {
	return Settings{Mode: ModeLocal, DataDir: "/var/lib/dispatchyard"}
}

func goodCluster() Settings {
	return Settings{
		Mode:         ModeCluster,
		PostgresDSN:  "postgres://broker@db.example.test:5432/dispatchyard",
		Listen:       ":8443",
		TLSCertFile:  "/etc/dispatchyard/tls.crt",
		TLSKeyFile:   "/etc/dispatchyard/tls.key",
		OIDCIssuer:   "https://id.example.test",
		OIDCClientID: "dispatchyard",
		PublicURL:    "https://dispatchyard.example.test",
		RolesFile:    "/etc/dispatchyard/roles.json",
		// A placeholder, not a real secret.
		OIDCClientSecret: "test-client-secret",
		MCPResource:      "https://dispatchyard.example.test/mcp",
		AgentAuthServers: "https://auth.example.test",
		AgentsFile:       "/etc/dispatchyard/agents.json",
		PostgresSchema:   "dispatchyard",
		MasterKeyFile:    "/etc/dispatchyard/master.key",
		AnswerKeyFile:    "/etc/dispatchyard/answer.key",
		KeysDir:          "/var/lib/dispatchyard/keys",

		CheckpointKeyFile: "/etc/dispatchyard/checkpoint.key",
		CheckpointDir:     "/var/lib/dispatchyard/checkpoints",
	}
}

func TestValidateAcceptsSafeSettings(t *testing.T) {
	tests := []struct {
		name string
		s    Settings
	}{
		{name: "local", s: goodLocal()},
		{name: "local relative data dir", s: Settings{Mode: ModeLocal, DataDir: "data"}},
		{name: "local with its own customer", s: with(goodLocal(), func(s *Settings) { s.Customer = "shop" })},
		{name: "cluster", s: goodCluster()},
		{name: "cluster issuer with a path", s: with(goodCluster(), func(s *Settings) {
			s.OIDCIssuer = "https://id.example.test/realms/main"
		})},
		{name: "cluster listen on one address", s: with(goodCluster(), func(s *Settings) {
			s.Listen = "10.0.0.5:443"
		})},
		{name: "cluster listen on IPv6", s: with(goodCluster(), func(s *Settings) {
			s.Listen = "[::1]:8443"
		})},
		{name: "cluster public URL with a port and a slash", s: with(goodCluster(), func(s *Settings) {
			s.PublicURL = "https://dispatchyard.example.test:8443/"
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.s.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestValidateRefusesUnsafeSettings is the table of every combination that
// must stop the start. Each case says which sentinel it wraps, so a security
// problem is never reported as a mere typo, and the words the message must
// hold, so the operator is told what is wrong and why.
func TestValidateRefusesUnsafeSettings(t *testing.T) {
	tests := []struct {
		name        string
		s           Settings
		wantUnsafe  bool
		wantInvalid bool
		wantMsg     []string
	}{
		// Mode.
		{
			name:        "mode not set",
			s:           with(goodLocal(), func(s *Settings) { s.Mode = "" }),
			wantInvalid: true,
			wantMsg:     []string{"mode is not set", `"local" or "cluster"`},
		},
		{
			name:        "unknown mode",
			s:           with(goodLocal(), func(s *Settings) { s.Mode = "dev" }),
			wantInvalid: true,
			wantMsg:     []string{`unknown mode "dev"`},
		},
		{
			name:        "mode is case sensitive",
			s:           with(goodCluster(), func(s *Settings) { s.Mode = "Cluster" }),
			wantInvalid: true,
			wantMsg:     []string{`unknown mode "Cluster"`},
		},

		// Cluster mode: TLS.
		{
			name:       "cluster without TLS cert",
			s:          with(goodCluster(), func(s *Settings) { s.TLSCertFile = "" }),
			wantUnsafe: true,
			wantMsg:    []string{"tls_cert_file", "only over TLS"},
		},
		{
			name:       "cluster without TLS key",
			s:          with(goodCluster(), func(s *Settings) { s.TLSKeyFile = "" }),
			wantUnsafe: true,
			wantMsg:    []string{"tls_key_file", "only over TLS"},
		},
		{
			name: "cluster without any TLS",
			s: with(goodCluster(), func(s *Settings) {
				s.TLSCertFile, s.TLSKeyFile = "", ""
			}),
			wantUnsafe: true,
			wantMsg:    []string{"tls_cert_file", "tls_key_file"},
		},

		// Cluster mode: sign-in.
		{
			name:       "cluster without sign-in issuer",
			s:          with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "" }),
			wantUnsafe: true,
			wantMsg:    []string{"oidc_issuer", "sign-in"},
		},
		{
			name:       "cluster without sign-in client id",
			s:          with(goodCluster(), func(s *Settings) { s.OIDCClientID = "" }),
			wantUnsafe: true,
			wantMsg:    []string{"oidc_client_id", "sign-in"},
		},
		{
			name: "cluster without any sign-in",
			s: with(goodCluster(), func(s *Settings) {
				s.OIDCIssuer, s.OIDCClientID = "", ""
			}),
			wantUnsafe: true,
			wantMsg:    []string{"oidc_issuer", "oidc_client_id"},
		},
		{
			name: "cluster without TLS or sign-in",
			s: with(goodCluster(), func(s *Settings) {
				s.TLSCertFile, s.TLSKeyFile, s.OIDCIssuer, s.OIDCClientID = "", "", "", ""
			}),
			wantUnsafe: true,
			wantMsg:    []string{"tls_cert_file", "tls_key_file", "oidc_issuer", "oidc_client_id"},
		},

		// Cluster mode: the issuer.
		{
			name:       "cluster http issuer",
			s:          with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "http://id.example.test" }),
			wantUnsafe: true,
			wantMsg:    []string{"oidc_issuer", "https"},
		},
		{
			name:       "cluster http issuer in capitals",
			s:          with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "HTTP://id.example.test" }),
			wantUnsafe: true,
			wantMsg:    []string{"oidc_issuer", "https"},
		},
		{
			name:        "cluster issuer with another scheme",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "ftp://id.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "https"},
		},
		{
			name:        "cluster issuer that is not a URL",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "id.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer"},
		},
		{
			name:        "cluster issuer that does not parse",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "https://id.example.test/%zz" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer"},
		},
		{
			name:        "cluster issuer without a host",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "https:///realm" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "host"},
		},
		{
			name:        "cluster issuer with a query",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "https://id.example.test/?a=b" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "query"},
		},
		{
			name:        "cluster issuer with a fragment",
			s:           with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "https://id.example.test/#x" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "fragment"},
		},
		{
			name: "cluster issuer with a user in it",
			s: with(goodCluster(), func(s *Settings) {
				s.OIDCIssuer = "https://admin:secret@id.example.test"
			}),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "user"},
		},

		// Cluster mode: where it stores and listens.
		{
			name:        "cluster without postgres",
			s:           with(goodCluster(), func(s *Settings) { s.PostgresDSN = "" }),
			wantInvalid: true,
			wantMsg:     []string{"postgres_dsn"},
		},
		{
			name:        "cluster without listen address",
			s:           with(goodCluster(), func(s *Settings) { s.Listen = "" }),
			wantInvalid: true,
			wantMsg:     []string{"listen"},
		},
		{
			name:        "cluster listen address without a port",
			s:           with(goodCluster(), func(s *Settings) { s.Listen = "8443" }),
			wantInvalid: true,
			wantMsg:     []string{"listen", `"8443"`},
		},
		{
			name:        "cluster with a data dir",
			s:           with(goodCluster(), func(s *Settings) { s.DataDir = "/var/lib/dispatchyard" }),
			wantInvalid: true,
			wantMsg:     []string{"data_dir", "local mode"},
		},

		// Local mode.
		{
			name:       "local with a listen address",
			s:          with(goodLocal(), func(s *Settings) { s.Listen = "127.0.0.1:8443" }),
			wantUnsafe: true,
			wantMsg:    []string{"listen", "no network port"},
		},
		{
			name:        "local with postgres",
			s:           with(goodLocal(), func(s *Settings) { s.PostgresDSN = "postgres://db/dy" }),
			wantInvalid: true,
			wantMsg:     []string{"postgres_dsn", "cluster mode"},
		},
		{
			name:        "local without data dir",
			s:           with(goodLocal(), func(s *Settings) { s.DataDir = "" }),
			wantInvalid: true,
			wantMsg:     []string{"data_dir"},
		},
		{
			name:        "local with a TLS cert",
			s:           with(goodLocal(), func(s *Settings) { s.TLSCertFile = "/etc/tls.crt" }),
			wantInvalid: true,
			wantMsg:     []string{"tls_cert_file", "no effect in local mode"},
		},
		{
			name:        "local with a TLS key",
			s:           with(goodLocal(), func(s *Settings) { s.TLSKeyFile = "/etc/tls.key" }),
			wantInvalid: true,
			wantMsg:     []string{"tls_key_file", "no effect in local mode"},
		},
		{
			name:        "local with a sign-in issuer",
			s:           with(goodLocal(), func(s *Settings) { s.OIDCIssuer = "https://id.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_issuer", "no effect in local mode"},
		},
		{
			name:        "local with a sign-in client id",
			s:           with(goodLocal(), func(s *Settings) { s.OIDCClientID = "dispatchyard" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_client_id", "no effect in local mode"},
		},
		{
			name: "local with a listen address and postgres",
			s: with(goodLocal(), func(s *Settings) {
				s.Listen, s.PostgresDSN = ":8443", "postgres://db/dy"
			}),
			wantUnsafe:  true,
			wantInvalid: true,
			wantMsg:     []string{"listen", "postgres_dsn"},
		},

		// The public address people reach the broker at.
		{
			name:        "cluster without public URL",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url is not set", "/auth/callback"},
		},
		{
			name:       "cluster http public URL",
			s:          with(goodCluster(), func(s *Settings) { s.PublicURL = "http://dy.example.test" }),
			wantUnsafe: true,
			wantMsg:    []string{"public_url", "https"},
		},
		{
			name:        "cluster public URL with another scheme",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "ftp://dy.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url is not an https URL"},
		},
		{
			name:        "cluster public URL that does not parse",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https://dy.example.test/%zz" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url is not a URL"},
		},
		{
			name:        "cluster public URL without a host",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https:///board" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url has no host"},
		},
		{
			name:        "cluster public URL with a path",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https://dy.example.test/dispatchyard" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url has a path", "__Host-"},
		},
		{
			name:        "cluster public URL with a query",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https://dy.example.test/?a=b" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url has a query"},
		},
		{
			name:        "cluster public URL with a fragment",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https://dy.example.test/#x" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url has a fragment"},
		},
		{
			name:        "cluster public URL with a user in it",
			s:           with(goodCluster(), func(s *Settings) { s.PublicURL = "https://u:hunter2@dy.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url has a user in it"},
		},
		{
			name:        "local with a public URL",
			s:           with(goodLocal(), func(s *Settings) { s.PublicURL = "https://dy.example.test" }),
			wantInvalid: true,
			wantMsg:     []string{"public_url", "no effect in local mode"},
		},

		// The client secret.
		{
			name:       "cluster without client secret",
			s:          with(goodCluster(), func(s *Settings) { s.OIDCClientSecret = "" }),
			wantUnsafe: true,
			wantMsg:    []string{"client secret is not set", "oidc_client_secret_file", "DISPATCHYARD_OIDC_CLIENT_SECRET"},
		},
		{
			name:        "local with a client secret",
			s:           with(goodLocal(), func(s *Settings) { s.OIDCClientSecret = "x" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_client_secret", "no effect in local mode"},
		},
		{
			name:        "local with a client secret file",
			s:           with(goodLocal(), func(s *Settings) { s.OIDCClientSecretFile = "/etc/secret" }),
			wantInvalid: true,
			wantMsg:     []string{"oidc_client_secret_file", "no effect in local mode"},
		},

		// Everything at once: every problem is named, not just the first.
		{
			name:        "empty cluster",
			s:           Settings{Mode: ModeCluster},
			wantUnsafe:  true,
			wantInvalid: true,
			wantMsg: []string{
				"tls_cert_file", "tls_key_file", "oidc_issuer", "oidc_client_id",
				"postgres_dsn", "listen", "public_url", "client secret",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.s.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if got := errors.Is(err, ErrUnsafe); got != tc.wantUnsafe {
				t.Errorf("errors.Is(err, ErrUnsafe) = %v, want %v; err:\n%v", got, tc.wantUnsafe, err)
			}
			if got := errors.Is(err, ErrInvalid); got != tc.wantInvalid {
				t.Errorf("errors.Is(err, ErrInvalid) = %v, want %v; err:\n%v", got, tc.wantInvalid, err)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

// TestValidateNamesEachProblemOnce checks that the error lists each problem
// on its own line, so an operator can fix them all in one go.
func TestValidateNamesEachProblemOnce(t *testing.T) {
	err := Settings{Mode: ModeCluster}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 16 {
		t.Fatalf("got %d problems, want 16:\n%v", len(lines), err)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "config: ") {
			t.Errorf("problem %q does not say it is about the config", l)
		}
	}
}

// TestValidateDoesNotLeakSecrets checks that a refused issuer URL with a
// password in it is not echoed back into logs.
func TestValidateDoesNotLeakSecrets(t *testing.T) {
	s := with(goodCluster(), func(s *Settings) { s.OIDCIssuer = "https://admin:hunter2@id.example.test" })
	err := s.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error repeats the password:\n%v", err)
	}
}

// TestValidatePublicURLDoesNotLeakSecrets checks the same for the public
// address.
func TestValidatePublicURLDoesNotLeakSecrets(t *testing.T) {
	s := with(goodCluster(), func(s *Settings) { s.PublicURL = "https://admin:hunter2@dy.example.test" })
	err := s.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error repeats the password:\n%v", err)
	}
}

// with returns s after f changed it.
func with(s Settings, f func(*Settings)) Settings {
	f(&s)
	return s
}

// Only local mode names its one customer, with an id a cluster would take.
func TestValidateCustomer(t *testing.T) {
	for name, s := range map[string]Settings{
		"no id":        with(goodLocal(), func(s *Settings) { s.Customer = "My Shop" }),
		"the registry": with(goodLocal(), func(s *Settings) { s.Customer = "_customers" }),
		"a cluster":    with(goodCluster(), func(s *Settings) { s.Customer = "shop" }),
	} {
		if err := s.Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "customer") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
