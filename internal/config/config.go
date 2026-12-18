// Package config holds the settings a Dispatchyard broker starts with and
// checks them strictly before anything opens.
//
// Local mode keeps its log in SQLite under DataDir and opens no network port.
// Cluster mode keeps its log in Postgres, listens on Listen, and refuses to
// start without TLS (a certificate and key) and sign-in (an OpenID Connect
// issuer and client id).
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
	"strings"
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
	// PostgresDSN is the Postgres connection string in cluster mode.
	PostgresDSN string `json:"postgres_dsn"`
	// Listen is the host:port the broker serves on in cluster mode.
	Listen string `json:"listen"`
	// TLSCertFile and TLSKeyFile are the PEM files of the cluster's TLS
	// certificate and its private key.
	TLSCertFile string `json:"tls_cert_file"`
	TLSKeyFile  string `json:"tls_key_file"`
	// OIDCIssuer is the https URL of the OpenID Connect provider people sign
	// in with in cluster mode, and OIDCClientID the broker's client id there.
	OIDCIssuer   string `json:"oidc_issuer"`
	OIDCClientID string `json:"oidc_client_id"`
	// MCPResource is the canonical https URL of the broker's MCP endpoint in
	// cluster mode: the resource agents' access tokens must name in their
	// audience (RFC 8707). AgentAuthServers lists, separated by spaces, the
	// issuer URLs of the OAuth authorization servers that issue those
	// tokens. AgentsFile is the JSON file of registered agents (see
	// LoadAgents). Set all three to serve the MCP endpoint over HTTPS.
	MCPResource      string `json:"mcp_resource"`
	AgentAuthServers string `json:"agent_auth_servers"`
	AgentsFile       string `json:"agents_file"`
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
	if s.Listen != "" {
		p.unsafef("listen is set in local mode: local mode opens no network port; " +
			"use cluster mode, with TLS and sign-in, to serve over the network")
	}
	if s.PostgresDSN != "" {
		p.invalidf("postgres_dsn is set in local mode: Postgres is for cluster mode; " +
			"local mode uses SQLite in data_dir")
	}
	for _, f := range []struct{ name, v string }{
		{"tls_cert_file", s.TLSCertFile}, {"tls_key_file", s.TLSKeyFile},
		{"oidc_issuer", s.OIDCIssuer}, {"oidc_client_id", s.OIDCClientID},
		{"mcp_resource", s.MCPResource}, {"agent_auth_servers", s.AgentAuthServers},
		{"agents_file", s.AgentsFile},
	} {
		if f.v != "" {
			p.invalidf("%s has no effect in local mode, which opens no port: remove it", f.name)
		}
	}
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
	if s.PostgresDSN == "" {
		p.invalidf("postgres_dsn is not set: cluster mode keeps its log in Postgres")
	}
	if s.Listen == "" {
		p.invalidf("listen is not set: cluster mode needs a host:port to serve on")
	} else if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		p.invalidf("listen %q is not a host:port, such as \":8443\"", s.Listen)
	}
	if s.DataDir != "" {
		p.invalidf("data_dir is set in cluster mode: it is for local mode; " +
			"cluster mode keeps its log in Postgres")
	}
	s.checkAgents(p)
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

// problems collects what Validate finds, so it can report all of it at once.
type problems []error

func (p *problems) invalidf(format string, a ...any) { p.addf(ErrInvalid, format, a...) }
func (p *problems) unsafef(format string, a ...any)  { p.addf(ErrUnsafe, format, a...) }

func (p *problems) addf(kind error, format string, a ...any) {
	*p = append(*p, fmt.Errorf("%w: "+format, append([]any{kind}, a...)...))
}
