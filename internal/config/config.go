// Package config holds the settings a Dispatchyard broker starts with and
// checks them strictly before anything opens.
//
// Local mode keeps its log in SQLite under DataDir and opens no network port.
// Cluster mode keeps its log in Postgres, listens on Listen, and refuses to
// start without TLS (a certificate and key) and sign-in (an OpenID Connect
// issuer and client id, and the public https address people reach the broker
// at, which the provider sends them back to).
//
// A setting can only make security stricter. There is deliberately no setting
// that turns TLS or sign-in off, allows plain HTTP, opens a port in local mode
// or makes anything else less strict than the default. Their absence is part of
// the design, not a gap to fill: a need for one is a design change and goes
// through review, not through a new key here.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Mode is how a broker runs: alone on one machine or as part of a cluster.
type Mode string

// The modes a broker can run in.
const (
	ModeLocal   Mode = "local"
	ModeCluster Mode = "cluster"
)

// Sentinel errors. Every problem Validate finds wraps exactly one of them, so
// a caller can tell a security refusal from a plain mistake with errors.Is.
var (
	// ErrInvalid marks a setting that is missing, malformed or misplaced.
	ErrInvalid = errors.New("config: invalid setting")
	// ErrUnsafe marks a setting that would weaken security.
	ErrUnsafe = errors.New("config: unsafe setting")
)

// Settings is what a broker starts with. The JSON names are also the
// environment variable names, upper-cased, after DISPATCHYARD_.
type Settings struct {
	// Mode is "local" or "cluster".
	Mode Mode `json:"mode"`
	// DataDir is the folder that holds the SQLite log in local mode.
	DataDir string `json:"data_dir"`
	// Customer is the id of the one customer of local mode, "local" when
	// empty. It is fixed once the log has events: everything in the log is
	// bound to it. Choose one no other install uses if the log may move to
	// a cluster one day.
	Customer string `json:"customer"`
	// PostgresDSN is the Postgres connection string in cluster mode, of the
	// app role: the role that may only read and append to the log, bound by
	// its row-level security. The broker refuses to run as the role that
	// owns the tables, a superuser or a role that bypasses row-level
	// security. The owner role sets up the tables first.
	PostgresDSN string `json:"postgres_dsn"`
	// PostgresSchema is the schema the log's tables are in, a lower-case
	// Postgres name.
	PostgresSchema string `json:"postgres_schema"`
	// MasterKeyFile is the file of the master key that wraps the customers'
	// keys blockers are sealed with, in cluster mode: 32 raw bytes,
	// readable by its owner only. The broker does not make one: losing it
	// makes every sealed field unreadable, so it is made and kept by the
	// operator, such as with `head -c 32 /dev/urandom`.
	MasterKeyFile string `json:"master_key_file"`
	// AnswerKeyFile is the file of the key the broker signs answers with
	// in cluster mode: a raw 32-byte Ed25519 seed, readable by its owner
	// only. The broker does not make one: every broker of the cluster
	// signs with the same key, which clients trust by its id, so a broker
	// that made its own would sign answers no client accepts. It is made
	// and kept by the operator, as the master key is, such as with
	// `head -c 32 /dev/urandom > answer.key && chmod 600 answer.key`, and
	// given to every broker of the cluster.
	AnswerKeyFile string `json:"answer_key_file"`
	// KeysDir is the folder of the customers' wrapped keys in cluster mode,
	// made for its owner only when missing. It must persist across
	// restarts, and every broker of the cluster must use the same folder,
	// such as on a volume they all mount: a customer's key is made once, by
	// a link that fails when another broker made it first, and every broker
	// reads it from there.
	KeysDir string `json:"keys_dir"`
	// CheckpointKeyFile is the private key file the broker signs
	// checkpoints of every customer's log with in cluster mode, ID.key, as
	// `dispatchyard keys checkpoint --out ID.key` makes it, readable by its
	// owner only; ID is the key's id, and the public key, ID.pub, beside
	// it, is what `dispatchyard log verify --checkpoint-key` trusts. The
	// broker does not make one: whoever checks the log must already trust
	// its public key, so it is made and kept by the operator.
	CheckpointKeyFile string `json:"checkpoint_key_file"`
	// CheckpointDir is the folder the broker writes the signed checkpoints
	// to in cluster mode, made for its owner only when missing. It must
	// persist across restarts. Only the leader writes to it, so brokers may
	// share it as they share keys_dir. A
	// checkpoint counts for as long as whoever can change the log cannot
	// change it, so it belongs on storage the database's owner cannot reach.
	CheckpointDir string `json:"checkpoint_dir"`
	// Listen is the host:port the broker serves on in cluster mode.
	Listen string `json:"listen"`
	// TLSCertFile and TLSKeyFile are the PEM files of the cluster's TLS
	// certificate and its private key.
	TLSCertFile string `json:"tls_cert_file"`
	TLSKeyFile  string `json:"tls_key_file"`
	// MetricsListen is the host:port to serve the Prometheus metrics page on
	// in cluster mode, /metrics, over plain HTTP, such as ":9090". The page
	// names no customer, agent or person, and asks for no sign-in, so let
	// only your monitoring reach the port. Empty serves none. Local mode has
	// a page of its own, on this machine alone.
	MetricsListen string `json:"metrics_listen"`
	// OIDCIssuer is the https URL of the OpenID Connect provider people sign
	// in with in cluster mode, and OIDCClientID the broker's client id there.
	OIDCIssuer   string `json:"oidc_issuer"`
	OIDCClientID string `json:"oidc_client_id"`
	// OIDCGroupsScope, when set, is one more scope a sign-in asks the
	// provider for, which it needs before it sends the groups claim the
	// roles are mapped from, such as "groups" for Dex. It is empty by
	// default, which asks for none, since some providers refuse a scope
	// they do not know.
	OIDCGroupsScope string `json:"oidc_groups_scope"`
	// MCPResource is the canonical https URL of the broker's MCP endpoint in
	// cluster mode: the resource agents' access tokens must name in their
	// audience (RFC 8707). AgentAuthServers lists, separated by spaces, the
	// issuer URLs of the OAuth authorization servers that issue those
	// tokens. AgentsFile is the JSON file of registered agents (see
	// LoadAgents). Cluster mode needs all three: it serves the MCP endpoint
	// to agents over HTTPS, at MCPResource's path.
	MCPResource      string `json:"mcp_resource"`
	AgentAuthServers string `json:"agent_auth_servers"`
	AgentsFile       string `json:"agents_file"`
	// PublicURL is the https address people reach the broker at in cluster
	// mode, such as https://dispatchyard.example.com. Sign-in sends them back
	// to its /auth/callback, so it is the redirect URL to register with the
	// provider. It has no path: the session cookie is bound to the whole site.
	PublicURL string `json:"public_url"`
	// OIDCClientSecretFile is a file holding the broker's client secret at
	// the provider, readable by its owner only. The secret may come from
	// DISPATCHYARD_OIDC_CLIENT_SECRET instead, but never from the settings
	// file, which is often less guarded. Load reads the file into
	// OIDCClientSecret.
	OIDCClientSecretFile string `json:"oidc_client_secret_file"`
	OIDCClientSecret     Secret `json:"oidc_client_secret"`
	// RolesFile is the JSON file that maps the sign-in provider's groups to
	// roles in cluster mode (see LoadRoles). It is required there: without
	// it no one signed in could do anything.
	RolesFile string `json:"roles_file"`
	// LeasePolicyFile is the JSON file of what admission decides by: the
	// floors of each kind of step, the bands of a machine's use and how
	// many leases may hold room at once (see LoadLeasePolicy). Empty keeps
	// the defaults, in either mode.
	LeasePolicyFile string `json:"lease_policy_file"`
	// CheckpointCopyFile is the JSON file of the object store bucket the
	// signed checkpoints are also copied to, each locked so that no one can
	// overwrite or delete it before its lock ends (see LoadCheckpointCopy).
	// Empty copies them nowhere.
	CheckpointCopyFile string `json:"checkpoint_copy_file"`
	// MachineListen is the host:port the broker serves machines on in
	// cluster mode, over TLS 1.3 with the cluster's certificate: node
	// agents join there with a one-time code and then use their own
	// certificates. MachineCACertFile and MachineCAKeyFile are the PEM
	// files of the CA that issues those certificates, as `dispatchyard
	// keys machine-ca` makes them, the key readable by its owner only. Set
	// all three, or none, and no machine can join.
	MachineListen     string `json:"machine_listen"`
	MachineCACertFile string `json:"machine_ca_cert_file"`
	MachineCAKeyFile  string `json:"machine_ca_key_file"`
	// MachineClustersFile is the JSON file of the Kubernetes clusters whose
	// nodes join with their agents' service account tokens, with no join
	// code. It needs the three settings above. Empty lists none.
	MachineClustersFile string `json:"machine_clusters_file"`
	// PluginsFile is the JSON file of the plugins an admin approved: the
	// publishers whose signatures count, and each plugin's program and
	// grants (see plugins.LoadApprovals). Empty starts no plugin.
	// PluginsDir is where each started plugin gets a directory of its
	// own, which must allow running programs; empty uses the system's
	// directory for temporary files.
	PluginsFile string `json:"plugins_file"`
	PluginsDir  string `json:"plugins_dir"`
	// PluginsSandbox is how each plugin is kept to what it needs:
	// "landlock", the default, runs it in a Landlock sandbox, which needs
	// Linux 5.13 or later with Landlock on; "none" runs it as the broker's
	// user with no sandbox, able to read every file the broker can.
	PluginsSandbox string `json:"plugins_sandbox"`
	// VaultPlugin is the name, in plugins_file, of the vault plugin the
	// broker takes its own secrets from in cluster mode: the key it signs
	// answers with, secret "answer_key" (its 32-byte seed in base64), when
	// answer_key_file is not set, and the database password, secret
	// "postgres_password", when postgres_dsn holds none.
	VaultPlugin string `json:"vault_plugin"`
	// VaultAddress is the vault's address as steps reach it, where
	// dispatchyard exec trades a model call's wrapped key for the key:
	// https, or http on a loopback address only. With vault_plugin set
	// and no vault_address, the broker asks for no keys: a step gets its
	// own from the vault, or starts with none.
	VaultAddress string `json:"vault_address"`
	// NotifierPlugin is the name, in plugins_file, of the notifier plugin
	// that tells people of each blocker only a person may answer, in
	// either mode; empty tells no one but the board.
	NotifierPlugin string `json:"notifier_plugin"`
	// ModelAccountsPlugin is the name, in plugins_file, of the model-account
	// plugin that calls models for the broker, in either mode, and says what
	// is left of its accounts' quotas; empty calls none.
	ModelAccountsPlugin string `json:"model_accounts_plugin"`
	// JudgmentModel turns on the judgment agent, in either mode: the model
	// that answers the blockers of levels A and B that no rule covers, as
	// "account/model", with an account and a model of the model-account
	// plugin. JudgmentTopModel, written the same way, is asked what the first
	// is not sure of; empty asks no second one. JudgmentCallsAnHour is the
	// most model calls it makes for a customer in an hour, 2 to 10000; empty
	// means 60.
	JudgmentModel       string `json:"judgment_model"`
	JudgmentTopModel    string `json:"judgment_top_model"`
	JudgmentCallsAnHour string `json:"judgment_calls_an_hour"`
	// PolicyPlugins names, in either mode, the plugin that decides by the
	// policies of each language: "language=plugin" pairs, by commas, such as
	// "cedar=cedar", each plugin one that plugins_file approves, of kind
	// policy. Without a language's, no rule with such a policy can be put
	// in, and none answers.
	PolicyPlugins string `json:"policy_plugins"`
	// AgentProtocols names, in either mode, the agents that do not speak MCP
	// and the plugin that speaks for each: "customer/agent=plugin" pairs, by
	// commas, each plugin one that plugins_file approves, of kind
	// agent_protocol. What such an agent waits for a person to answer is raised
	// as its blocker. A plugin speaks for no agent that is not named here.
	AgentProtocols string `json:"agent_protocols"`
	// Runners names, in cluster mode, the machines whose steps a runner
	// plugin runs, with no node agent there: "customer/machine=plugin"
	// pairs, by commas, each plugin one that plugins_file approves, of
	// kind runner. An agent's dispatchyard exec sends such a machine's
	// step to the broker, which runs it through that plugin, for that
	// customer's leases only.
	Runners string `json:"runners"`
}

// RunnerMachine is a customer's machine that a runner plugin runs steps
// on.
type RunnerMachine struct {
	Customer, Machine string
}

// RunnerPlugins is Runners read: each machine's runner plugin. Validate
// has checked it.
func (s Settings) RunnerPlugins() map[RunnerMachine]string {
	m, _ := parseRunners(s.Runners)
	return m
}

func parseRunners(v string) (map[RunnerMachine]string, error) {
	m := map[RunnerMachine]string{}
	for pair := range strings.SplitSeq(v, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		where, plugin, ok := strings.Cut(pair, "=")
		customer, machine, ok2 := strings.Cut(strings.TrimSpace(where), "/")
		k := RunnerMachine{Customer: strings.TrimSpace(customer), Machine: strings.TrimSpace(machine)}
		plugin = strings.TrimSpace(plugin)
		switch {
		case !ok || !ok2 || k.Customer == "" || k.Machine == "" || plugin == "" || strings.Contains(k.Machine, "/"):
			return nil, fmt.Errorf("%q is not customer/machine=plugin", pair)
		case m[k] != "":
			return nil, fmt.Errorf("machine %s/%s is named twice", k.Customer, k.Machine)
		}
		m[k] = plugin
	}
	return m, nil
}

// Validate checks the settings as a whole and returns nil only when the broker
// may start with them. Otherwise it returns every problem it found, one per
// line, each saying what is wrong and why, each wrapping ErrUnsafe or
// ErrInvalid. It never repeats a connection string or an issuer URL, since
// either may hold a password.
func (s Settings) Validate() error {
	var p problems
	switch s.Mode {
	case ModeLocal:
		s.checkLocal(&p)
	case ModeCluster:
		s.checkCluster(&p)
	case "":
		p.invalidf(`mode is not set: set it to "local" or "cluster"`)
	default:
		p.invalidf(`unknown mode %q: set it to "local" or "cluster"`, s.Mode)
	}
	return errors.Join(p...)
}

func (s Settings) checkLocal(p *problems) {
	if s.DataDir == "" {
		p.invalidf("data_dir is not set: local mode keeps its log there")
	}
	if s.Customer != "" && !customer.ValidID(eventlog.CustomerID(s.Customer)) {
		p.invalidf("customer %q is not an id: 1 to 63 lower-case letters, digits and hyphens, starting with a letter", s.Customer)
	}
	if s.Listen != "" {
		p.unsafef("listen is set in local mode: local mode opens no network port; " +
			"use cluster mode, with TLS and sign-in, to serve over the network")
	}
	if s.PostgresDSN != "" {
		p.invalidf("postgres_dsn is set in local mode: Postgres is for cluster mode; " +
			"local mode uses SQLite in data_dir")
	}
	for _, f := range []struct{ name, v string }{
		{"postgres_schema", s.PostgresSchema}, {"master_key_file", s.MasterKeyFile}, {"keys_dir", s.KeysDir},
		{"answer_key_file", s.AnswerKeyFile},
		{"checkpoint_key_file", s.CheckpointKeyFile}, {"checkpoint_dir", s.CheckpointDir},
		{"vault_plugin", s.VaultPlugin}, {"vault_address", s.VaultAddress},
	} {
		if f.v != "" {
			p.invalidf("%s has no effect in local mode, which keeps its log and keys in data_dir: "+
				"remove it", f.name)
		}
	}
	for _, f := range []struct{ name, v string }{
		{"tls_cert_file", s.TLSCertFile}, {"tls_key_file", s.TLSKeyFile},
		{"oidc_issuer", s.OIDCIssuer}, {"oidc_client_id", s.OIDCClientID},
		{"oidc_groups_scope", s.OIDCGroupsScope},
		{"mcp_resource", s.MCPResource}, {"agent_auth_servers", s.AgentAuthServers},
		{"agents_file", s.AgentsFile},
		{"public_url", s.PublicURL},
		{"oidc_client_secret_file", s.OIDCClientSecretFile},
		{"oidc_client_secret", string(s.OIDCClientSecret)},
		{"roles_file", s.RolesFile},
		{"metrics_listen", s.MetricsListen},
		{"machine_listen", s.MachineListen}, {"machine_ca_cert_file", s.MachineCACertFile},
		{"machine_ca_key_file", s.MachineCAKeyFile}, {"machine_clusters_file", s.MachineClustersFile},
		{"runners", s.Runners},
	} {
		if f.v != "" {
			p.invalidf("%s has no effect in local mode, which opens no port: remove it", f.name)
		}
	}
	s.checkPlugins(p)
}

func (s Settings) checkCluster(p *problems) {
	if s.TLSCertFile == "" {
		p.unsafef("tls_cert_file is not set: cluster mode serves only over TLS")
	}
	if s.TLSKeyFile == "" {
		p.unsafef("tls_key_file is not set: cluster mode serves only over TLS")
	}
	if s.OIDCIssuer == "" {
		p.unsafef("oidc_issuer is not set: cluster mode needs sign-in for people")
	} else {
		checkIssuer(p, "oidc_issuer", s.OIDCIssuer)
	}
	if s.OIDCClientID == "" {
		p.unsafef("oidc_client_id is not set: cluster mode needs sign-in for people")
	}
	if s.OIDCClientSecret == "" {
		p.unsafef("the OpenID Connect client secret is not set: cluster mode needs sign-in " +
			"for people; put it in a file named by oidc_client_secret_file, " +
			"or in DISPATCHYARD_OIDC_CLIENT_SECRET")
	}
	if s.OIDCGroupsScope != "" && !isScopeToken(s.OIDCGroupsScope) {
		p.invalidf("oidc_groups_scope must be one scope, other than openid, email and profile, " +
			"of printable ASCII with no space, quote or backslash, such as groups")
	}
	if s.PublicURL == "" {
		p.invalidf("public_url is not set: sign-in sends people back to its /auth/callback, " +
			"so set it to the https address people reach the broker at")
	} else {
		checkPublicURL(p, s.PublicURL)
	}
	if s.RolesFile == "" {
		p.invalidf("roles_file is not set: name the file that maps the sign-in groups " +
			"to roles, or no one signed in can do anything")
	}
	if s.PostgresDSN == "" {
		p.invalidf("postgres_dsn is not set: cluster mode keeps its log in Postgres")
	}
	checkSchema(p, s.PostgresSchema)
	if s.MasterKeyFile == "" {
		p.invalidf("master_key_file is not set: cluster mode seals blockers with keys that " +
			"a master key in that file wraps")
	}
	if s.KeysDir == "" {
		p.invalidf("keys_dir is not set: cluster mode keeps the customers' wrapped keys in that folder")
	}
	if s.AnswerKeyFile == "" && s.VaultPlugin == "" {
		p.invalidf("answer_key_file is not set: cluster mode signs answers with the key in that file, " +
			"or in the vault that vault_plugin names")
	}
	if s.VaultPlugin != "" && s.PluginsFile == "" {
		p.invalidf("vault_plugin is set without plugins_file, which approves it")
	}
	checkVaultAddress(p, s.VaultPlugin, s.VaultAddress)
	s.checkCheckpoints(p)
	if s.Listen == "" {
		p.invalidf("listen is not set: cluster mode needs a host:port to serve on")
	} else if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		p.invalidf("listen %q is not a host:port, such as \":8443\"", s.Listen)
	}
	if s.Customer != "" {
		p.invalidf("customer is set in cluster mode: it names local mode's one customer; " +
			"agents_file names a cluster's")
	}
	if s.DataDir != "" {
		p.invalidf("data_dir is set in cluster mode: it is for local mode; " +
			"cluster mode keeps its log in Postgres")
	}
	s.checkAgents(p)
	s.checkMachines(p)
	if s.MetricsListen != "" {
		if _, _, err := net.SplitHostPort(s.MetricsListen); err != nil {
			p.invalidf("metrics_listen %q is not a host:port, such as \":9090\"", s.MetricsListen)
		} else if s.MetricsListen == s.Listen || s.MetricsListen == s.MachineListen {
			p.invalidf("metrics_listen is taken: the metrics page is served on a port of its own")
		}
	}
	s.checkPlugins(p)
}

// checkMachines checks the settings machine_listen, machine_ca_cert_file
// and machine_ca_key_file: all three or none, and machine_clusters_file
// only with them.
func (s Settings) checkMachines(p *problems) {
	set := 0
	for _, v := range []string{s.MachineListen, s.MachineCACertFile, s.MachineCAKeyFile} {
		if v != "" {
			set++
		}
	}
	switch {
	case set == 0:
		if s.MachineClustersFile != "" {
			p.invalidf("machine_clusters_file needs machine_listen, machine_ca_cert_file and machine_ca_key_file: " +
				"its nodes join on the machines' port")
		}
		return
	case set < 3:
		p.invalidf("machine_listen, machine_ca_cert_file and machine_ca_key_file go together: " +
			"set all three for machines to join, or none")
	}
	if s.MachineListen == "" {
		return
	}
	if _, port, err := net.SplitHostPort(s.MachineListen); err != nil {
		p.invalidf("machine_listen %q is not a host:port, such as \":8444\"", s.MachineListen)
	} else if s.MachineListen == s.Listen && port != "0" {
		p.invalidf("machine_listen is listen: machines are served on a port of their own")
	}
}

// The values of plugins_sandbox.
const (
	SandboxLandlock = "landlock"
	SandboxNone     = "none"
)

// checkPlugins checks the settings plugins_file, plugins_dir and
// plugins_sandbox.
func (s Settings) checkPlugins(p *problems) {
	if s.PluginsDir != "" && s.PluginsFile == "" {
		p.invalidf("plugins_dir is set without plugins_file: no plugin would start there")
	}
	if s.NotifierPlugin != "" && s.PluginsFile == "" {
		p.invalidf("notifier_plugin is set without plugins_file, which approves it")
	}
	if s.ModelAccountsPlugin != "" && s.PluginsFile == "" {
		p.invalidf("model_accounts_plugin is set without plugins_file, which approves it")
	}
	s.checkJudgment(p)
	if _, err := parsePolicies(s.PolicyPlugins); err != nil {
		p.invalidf("policy_plugins: %v; write it as language=plugin pairs, by commas", err)
	}
	if s.PolicyPlugins != "" && s.PluginsFile == "" {
		p.invalidf("policy_plugins is set without plugins_file, which approves them")
	}
	if _, err := parseSpoken(s.AgentProtocols); err != nil {
		p.invalidf("agent_protocols: %v; write it as customer/agent=plugin pairs, by commas", err)
	}
	if s.AgentProtocols != "" && s.PluginsFile == "" {
		p.invalidf("agent_protocols is set without plugins_file, which approves them")
	}
	if _, err := parseRunners(s.Runners); err != nil {
		p.invalidf("runners: %v; write it as customer/machine=plugin pairs, by commas", err)
	}
	if s.Runners != "" && s.PluginsFile == "" {
		p.invalidf("runners is set without plugins_file, which approves its plugins")
	}
	if s.PluginsDir != "" && !filepath.IsAbs(s.PluginsDir) {
		p.invalidf("plugins_dir %q is not an absolute path", s.PluginsDir)
	}
	if s.PluginsSandbox != "" && s.PluginsSandbox != SandboxLandlock && s.PluginsSandbox != SandboxNone {
		p.invalidf("plugins_sandbox is %q; want %q or %q", s.PluginsSandbox, SandboxLandlock, SandboxNone)
	}
}

// checkCheckpoints checks the settings checkpoint_key_file and checkpoint_dir.
func (s Settings) checkCheckpoints(p *problems) {
	if s.CheckpointKeyFile == "" {
		p.invalidf("checkpoint_key_file is not set: cluster mode signs checkpoints of the log " +
			"with the key in that file; make one with dispatchyard keys checkpoint")
	} else if id, ok := strings.CutSuffix(filepath.Base(s.CheckpointKeyFile), ".key"); !ok || id == "" {
		p.invalidf("checkpoint_key_file must be named ID.key, as dispatchyard keys checkpoint " +
			"makes it, with its public key ID.pub beside it")
	}
	if s.CheckpointDir == "" {
		p.invalidf("checkpoint_dir is not set: cluster mode writes the signed checkpoints " +
			"of the log to that folder")
	}
}

// maxSchemaName is the longest name Postgres keeps whole.
const maxSchemaName = 63

// checkSchema checks the setting postgres_schema.
func checkSchema(p *problems, schema string) {
	if schema == "" {
		p.invalidf("postgres_schema is not set: name the schema the log's tables are in")
		return
	}
	if err := CheckPostgresSchema(schema); err != nil {
		*p = append(*p, fmt.Errorf("%w: postgres_schema: %w", ErrInvalid, err))
	}
}

// CheckPostgresSchema returns nil when name may name the cluster's Postgres
// schema: a lower-case letter or an underscore, then lower-case letters,
// digits and underscores, so it means the same quoted or not, and at most
// 63 bytes, which Postgres keeps whole.
func CheckPostgresSchema(name string) error {
	if len(name) > maxSchemaName {
		return fmt.Errorf("%q is over %d bytes, which Postgres would cut short", name, maxSchemaName)
	}
	for i, c := range []byte(name) {
		if c != '_' && (c < 'a' || c > 'z') && (i == 0 || c < '0' || c > '9') {
			return fmt.Errorf("%q is not a lower-case name of letters, digits and "+
				"underscores that starts with a letter or underscore", name)
		}
	}
	if name == "" {
		return errors.New("the schema's name is empty")
	}
	return nil
}

// checkIssuer checks the issuer URL in the setting called name: an https URL
// with a host and no query, fragment or user, as OpenID Connect Discovery and
// RFC 8414 require.
func checkIssuer(p *problems, name, issuer string) {
	u, err := url.Parse(issuer)
	if err != nil {
		p.invalidf("%s is not a URL: it must be an https URL", name)
		return
	}
	switch {
	case strings.EqualFold(u.Scheme, "http"):
		p.unsafef("%s uses http: sign-in must use https, "+
			"or tokens can be read and changed on the way", name)
	case !strings.EqualFold(u.Scheme, "https"):
		p.invalidf("%s is not an https URL", name)
	}
	if u.Scheme != "" && u.Host == "" {
		p.invalidf("%s has no host", name)
	}
	if u.User != nil {
		p.invalidf("%s has a user in it: an issuer URL holds no credentials", name)
	}
	if u.RawQuery != "" || u.ForceQuery {
		p.invalidf("%s has a query: an issuer URL has none", name)
	}
	if u.Fragment != "" {
		p.invalidf("%s has a fragment: an issuer URL has none", name)
	}
}

// isScopeToken reports whether s is one OAuth scope token (RFC 6749,
// section 3.3) other than the scopes every sign-in asks for.
func isScopeToken(s string) bool {
	if s == "openid" || s == "email" || s == "profile" {
		return false
	}
	for _, c := range []byte(s) {
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// checkPublicURL checks the broker's public address: an https URL with a
// host and nothing after it. The session cookie has the __Host- prefix, which
// binds it to the whole site, so the broker cannot live under a path.
func checkPublicURL(p *problems, public string) {
	u, err := url.Parse(public)
	if err != nil {
		p.invalidf("public_url is not a URL: it must be an https URL")
		return
	}
	switch {
	case strings.EqualFold(u.Scheme, "http"):
		p.unsafef("public_url uses http: people sign in at it, so it must use https")
	case !strings.EqualFold(u.Scheme, "https"):
		p.invalidf("public_url is not an https URL")
	}
	if u.Host == "" {
		p.invalidf("public_url has no host")
	}
	if u.User != nil {
		p.invalidf("public_url has a user in it: it is the address people open")
	}
	if u.Path != "" && u.Path != "/" {
		p.invalidf("public_url has a path: the broker is served at the root of its " +
			"address, since its __Host- session cookie covers the whole site")
	}
	if u.RawQuery != "" || u.ForceQuery {
		p.invalidf("public_url has a query: it has none")
	}
	if u.Fragment != "" {
		p.invalidf("public_url has a fragment: it has none")
	}
}

// checkVaultAddress checks vault_address: a URL with no path, https, or
// http on a loopback address only, and only with a vault.
func checkVaultAddress(p *problems, plugin, address string) {
	if address == "" {
		return
	}
	if plugin == "" {
		p.invalidf("vault_address is set without vault_plugin, which issues the keys")
	}
	u, err := url.Parse(address)
	switch {
	case err != nil || u.Host == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "":
		p.invalidf("vault_address is not a URL with no path, such as https://bao.example.com:8200")
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopbackHost(u.Hostname()):
	case u.Scheme == "http":
		p.unsafef("vault_address uses http: steps send their wrapped keys there, so it must use https, " +
			"or http on a loopback address only")
	default:
		p.invalidf("vault_address is not an https URL")
	}
}

// isLoopbackHost reports whether host is localhost or a loopback address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// problems collects what Validate finds, so it can report all of it at once.
type problems []error

func (p *problems) invalidf(format string, a ...any) { p.addf(ErrInvalid, format, a...) }
func (p *problems) unsafef(format string, a ...any)  { p.addf(ErrUnsafe, format, a...) }

func (p *problems) addf(kind error, format string, a ...any) {
	*p = append(*p, fmt.Errorf("%w: "+format, append([]any{kind}, a...)...))
}
