package config

import (
	"errors"
	"strings"
	"testing"
)

// Cluster mode keeps its log in a Postgres schema, seals blockers with a
// master key from a file and customers' keys in a folder, and signs
// checkpoints of the log with a key from a file into a folder: all are
// required there, and have no effect in local mode, which keeps all of it
// in data_dir.
func TestValidateClusterStoreSettings(t *testing.T) {
	for _, schema := range []string{"dispatchyard", "dy_prod_2", "_x", strings.Repeat("a", 63)} {
		t.Run("accepts schema "+schema, func(t *testing.T) {
			if err := with(goodCluster(), func(s *Settings) { s.PostgresSchema = schema }).Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
	tests := []struct {
		name    string
		s       Settings
		wantMsg []string
	}{
		{"no schema", with(goodCluster(), func(s *Settings) { s.PostgresSchema = "" }),
			[]string{"postgres_schema is not set"}},
		{"an upper-case schema", with(goodCluster(), func(s *Settings) { s.PostgresSchema = "Dispatchyard" }),
			[]string{"postgres_schema"}},
		{"a schema with a quote", with(goodCluster(), func(s *Settings) { s.PostgresSchema = `dy"; drop` }),
			[]string{"postgres_schema"}},
		{"a schema starting with a digit", with(goodCluster(), func(s *Settings) { s.PostgresSchema = "1dy" }),
			[]string{"postgres_schema"}},
		{"a schema too long", with(goodCluster(), func(s *Settings) { s.PostgresSchema = strings.Repeat("a", 64) }),
			[]string{"postgres_schema", "63"}},
		{"no master key file", with(goodCluster(), func(s *Settings) { s.MasterKeyFile = "" }),
			[]string{"master_key_file is not set"}},
		{"no keys folder", with(goodCluster(), func(s *Settings) { s.KeysDir = "" }),
			[]string{"keys_dir is not set"}},
		{"no answer key file", with(goodCluster(), func(s *Settings) { s.AnswerKeyFile = "" }),
			[]string{"answer_key_file is not set"}},
		{"no checkpoint key file", with(goodCluster(), func(s *Settings) { s.CheckpointKeyFile = "" }),
			[]string{"checkpoint_key_file is not set"}},
		{"a checkpoint key file not named ID.key", with(goodCluster(), func(s *Settings) {
			s.CheckpointKeyFile = "/etc/dy/checkpoint.pem"
		}), []string{"checkpoint_key_file", ".key"}},
		{"a checkpoint key file named only .key", with(goodCluster(), func(s *Settings) {
			s.CheckpointKeyFile = "/etc/dy/.key"
		}), []string{"checkpoint_key_file", ".key"}},
		{"no checkpoint folder", with(goodCluster(), func(s *Settings) { s.CheckpointDir = "" }),
			[]string{"checkpoint_dir is not set"}},
		{"local with a checkpoint key file", with(goodLocal(), func(s *Settings) { s.CheckpointKeyFile = "/k.key" }),
			[]string{"checkpoint_key_file", "no effect in local mode"}},
		{"local with a checkpoint folder", with(goodLocal(), func(s *Settings) { s.CheckpointDir = "/c" }),
			[]string{"checkpoint_dir", "no effect in local mode"}},
		{"local with an answer key file", with(goodLocal(), func(s *Settings) { s.AnswerKeyFile = "/k" }),
			[]string{"answer_key_file", "no effect in local mode"}},
		{"local with a schema", with(goodLocal(), func(s *Settings) { s.PostgresSchema = "dy" }),
			[]string{"postgres_schema", "no effect in local mode"}},
		{"local with a master key file", with(goodLocal(), func(s *Settings) { s.MasterKeyFile = "/k" }),
			[]string{"master_key_file", "no effect in local mode"}},
		{"local with a keys folder", with(goodLocal(), func(s *Settings) { s.KeysDir = "/k" }),
			[]string{"keys_dir", "no effect in local mode"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.s.Validate()
			if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrUnsafe) {
				t.Fatalf("Validate() = %v, want it invalid, not unsafe", err)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestLoadReadsTheClusterStoreSettings(t *testing.T) {
	s, err := Load("", clusterEnv)
	if err != nil {
		t.Fatal(err)
	}
	if s.PostgresSchema != "dispatchyard" || s.MasterKeyFile != "/etc/dy/master.key" || s.KeysDir != "/var/lib/dy/keys" ||
		s.AnswerKeyFile != "/etc/dy/answer.key" || s.CheckpointKeyFile != "/etc/dy/checkpoint.key" ||
		s.CheckpointDir != "/var/lib/dy/checkpoints" {
		t.Errorf("Load() = schema %q, master key %q, keys %q, answer key %q, checkpoint key %q, checkpoints %q",
			s.PostgresSchema, s.MasterKeyFile, s.KeysDir, s.AnswerKeyFile, s.CheckpointKeyFile, s.CheckpointDir)
	}
}

// The schema's name is checked the same way wherever it is given: in the
// settings and to `dispatchyard migrate`.
func TestCheckPostgresSchema(t *testing.T) {
	for name, want := range map[string]bool{
		"dispatchyard": true, "dy_2": true, "_x": true,
		"": false, "Dy": false, "2dy": false, "dy-prod": false, `dy"x`: false, strings.Repeat("a", 64): false,
	} {
		if err := CheckPostgresSchema(name); (err == nil) != want {
			t.Errorf("CheckPostgresSchema(%q) = %v, want ok %v", name, err, want)
		}
	}
}
