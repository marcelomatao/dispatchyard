package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// envPrefix starts every environment variable this package reads.
	envPrefix = "DISPATCHYARD_"
	// testEnvPrefix starts the variables the test suite reads, such as
	// DISPATCHYARD_TEST_POSTGRES_DSN. They are not settings, so Load skips
	// them rather than refusing a broker started from a test's environment.
	testEnvPrefix = envPrefix + "TEST_"
	// maxFileSize bounds the settings file. A real one is well under a
	// kilobyte, so anything near this is a wrong path, not a config.
	maxFileSize = 1 << 20
	// maxSecretSize bounds the client secret file, for the same reason.
	maxSecretSize = 64 << 10
	// secretKey is the setting the settings file may not hold.
	secretKey = "oidc_client_secret" //nolint:gosec // the name of a setting, not a credential
)

// commandEnv are the variables that the command line reads to find a
// broker: a person may have them set where they start one.
var commandEnv = []string{envPrefix + "HOME", envPrefix + "SOCKET"}

// Load reads the settings from the JSON file at path, if path is not empty,
// then lets each DISPATCHYARD_<NAME> variable in environ (as os.Environ
// returns it) replace the file's value, an empty variable included. It then
// checks the result with Validate and returns it only if it is valid.
//
// An unknown key in the file or an unknown DISPATCHYARD_ variable is an error
// that wraps ErrInvalid, so a misspelt setting never goes unnoticed. Keys and
// variable names match exactly, case included. On any error Load returns the
// zero Settings.
func Load(path string, environ []string) (Settings, error) {
	var s Settings
	if path != "" {
		if err := s.readFile(path); err != nil {
			return Settings{}, err
		}
	}
	if err := s.applyEnv(environ); err != nil {
		return Settings{}, err
	}
	if err := s.readSecret(); err != nil {
		return Settings{}, err
	}
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// readFile fills s from the JSON object in the file at path.
func (s *Settings) readFile(path string) error {
	b, err := readSmallFile(path)
	if err != nil {
		return err
	}

	// encoding/json matches keys without regard to case, so check the keys
	// exactly first; DisallowUnknownFields below then catches anything else.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	known := s.fields()
	var p problems
	delete(known, secretKey)
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if k == secretKey {
			p.invalidf("%s: %s may not be in the settings file: name a file that holds it, "+
				"readable by its owner only, with oidc_client_secret_file, "+
				"or set DISPATCHYARD_OIDC_CLIENT_SECRET", path, k)
			continue
		}
		if _, ok := known[k]; !ok {
			p.invalidf("%s: unknown key %q; the keys are %s", path, k, knownNames(known, ""))
		}
	}
	if len(p) > 0 {
		return errors.Join(p...)
	}

	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(s); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	return nil
}

// readSmallFile returns the contents of the file at path, refusing one over
// maxFileSize bytes.
func readSmallFile(path string) ([]byte, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// The file is only read, so a failed close loses nothing.
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if len(b) > maxFileSize {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrInvalid, path, maxFileSize)
	}
	return b, nil
}

// applyEnv sets each field whose DISPATCHYARD_ variable is in environ.
func (s *Settings) applyEnv(environ []string) error {
	byEnv := make(map[string]*string)
	for k, f := range s.fields() {
		byEnv[envPrefix+strings.ToUpper(k)] = f
	}
	var p problems
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, envPrefix) || strings.HasPrefix(name, testEnvPrefix) {
			continue
		}
		f, ok := byEnv[name]
		if !ok && slices.Contains(commandEnv, name) {
			continue
		}
		if !ok {
			// Only the name: the value may be a secret.
			p.invalidf("unknown environment variable %s; the variables are %s",
				name, knownNames(s.fields(), envPrefix))
			continue
		}
		*f = value
	}
	return errors.Join(p...)
}

// readSecret reads the client secret from OIDCClientSecretFile in cluster
// mode, refusing a file that group or others can read. Validate catches the
// file named in local mode. No error shows the secret.
func (s *Settings) readSecret() error {
	if s.Mode != ModeCluster || s.OIDCClientSecretFile == "" {
		return nil
	}
	if s.OIDCClientSecret != "" {
		return fmt.Errorf("%w: oidc_client_secret_file and DISPATCHYARD_OIDC_CLIENT_SECRET "+
			"are both set: set one, not both", ErrInvalid)
	}
	secret, err := readSecretFile("oidc_client_secret_file", s.OIDCClientSecretFile)
	if err != nil {
		return err
	}
	s.OIDCClientSecret = secret
	return nil
}

// readSecretFile reads the secret in the file at path, named by the
// setting called name, refusing a file that group or others can read. No
// error shows the secret.
func readSecretFile(name, path string) (Secret, error) {
	// The mode checked is that of the file opened, not of whatever was at
	// path a moment earlier.
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("config: %s: %w", name, err)
	}
	// The file is only read, so a failed close loses nothing.
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("config: %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s %s is not a regular file", ErrInvalid, name, path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("%w: %s %s has mode %04o, so group or others "+
			"can read it; run chmod 600 on it", ErrUnsafe, name, path, uint32(perm))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecretSize+1))
	if err != nil {
		return "", fmt.Errorf("config: %s: %w", name, err)
	}
	if len(b) > maxSecretSize {
		return "", fmt.Errorf("%w: %s %s is over %d bytes", ErrInvalid, name, path, maxSecretSize)
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("%w: %s %s is empty", ErrInvalid, name, path)
	}
	return Secret(secret), nil
}

// fields maps each setting's JSON name to the field it sets. Every field of
// Settings is here; a test checks this against the struct tags.
func (s *Settings) fields() map[string]*string {
	return map[string]*string{
		"mode":                 (*string)(&s.Mode),
		"data_dir":             &s.DataDir,
		"customer":             &s.Customer,
		"postgres_dsn":         &s.PostgresDSN,
		"postgres_schema":      &s.PostgresSchema,
		"master_key_file":      &s.MasterKeyFile,
		"answer_key_file":      &s.AnswerKeyFile,
		"keys_dir":             &s.KeysDir,
		"listen":               &s.Listen,
		"tls_cert_file":        &s.TLSCertFile,
		"tls_key_file":         &s.TLSKeyFile,
		"oidc_issuer":          &s.OIDCIssuer,
		"oidc_client_id":       &s.OIDCClientID,
		"oidc_groups_scope":    &s.OIDCGroupsScope,
		"mcp_resource":         &s.MCPResource,
		"agent_auth_servers":   &s.AgentAuthServers,
		"agents_file":          &s.AgentsFile,
		"public_url":           &s.PublicURL,
		"roles_file":           &s.RolesFile,
		"lease_policy_file":    &s.LeasePolicyFile,
		"checkpoint_copy_file": &s.CheckpointCopyFile,
		"metrics_listen":       &s.MetricsListen,
		"machine_listen":       &s.MachineListen,
		"machine_ca_cert_file": &s.MachineCACertFile,
		"machine_ca_key_file":  &s.MachineCAKeyFile,

		"machine_clusters_file": &s.MachineClustersFile,

		"plugins_file":          &s.PluginsFile,
		"plugins_dir":           &s.PluginsDir,
		"plugins_sandbox":       &s.PluginsSandbox,
		"vault_plugin":          &s.VaultPlugin,
		"vault_address":         &s.VaultAddress,
		"notifier_plugin":       &s.NotifierPlugin,
		"model_accounts_plugin": &s.ModelAccountsPlugin,
		"policy_plugins":        &s.PolicyPlugins,
		"agent_protocols":       &s.AgentProtocols,
		"runners":               &s.Runners,

		"judgment_model":         &s.JudgmentModel,
		"judgment_top_model":     &s.JudgmentTopModel,
		"judgment_calls_an_hour": &s.JudgmentCallsAnHour,

		"oidc_client_secret_file": &s.OIDCClientSecretFile,
		"checkpoint_key_file":     &s.CheckpointKeyFile,
		"checkpoint_dir":          &s.CheckpointDir,
		secretKey:                 (*string)(&s.OIDCClientSecret),
	}
}

// knownNames lists the setting names, sorted, as file keys (prefix "") or as
// environment variables (prefix envPrefix).
func knownNames(fields map[string]*string, prefix string) string {
	names := make([]string, 0, len(fields))
	for k := range fields {
		if prefix != "" {
			k = prefix + strings.ToUpper(k)
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
