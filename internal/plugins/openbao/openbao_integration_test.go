//go:build integration && linux

package openbao

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// bao is an OpenBao to test against: DISPATCHYARD_TEST_OPENBAO_ADDR and a
// root token in DISPATCHYARD_TEST_OPENBAO_TOKEN, with Postgres from
// DISPATCHYARD_TEST_POSTGRES_DSN for its database engine to make keys in.
// DISPATCHYARD_TEST_OPENBAO_POSTGRES_HOST is Postgres's host:port as
// OpenBao reaches it, when that differs from the DSN's.
type bao struct {
	root     *client
	dsn      string
	db, kv   string // the mounts of this test's engine and store
	policy   string
	pgHostIn string
}

func newBao(t *testing.T) *bao {
	t.Helper()
	addr, token := os.Getenv("DISPATCHYARD_TEST_OPENBAO_ADDR"), os.Getenv("DISPATCHYARD_TEST_OPENBAO_TOKEN")
	dsn := os.Getenv("DISPATCHYARD_TEST_POSTGRES_DSN")
	if addr == "" || token == "" || dsn == "" {
		t.Skip("DISPATCHYARD_TEST_OPENBAO_ADDR, DISPATCHYARD_TEST_OPENBAO_TOKEN or DISPATCHYARD_TEST_POSTGRES_DSN is not set")
	}
	root, err := newClient(addr, token)
	if err != nil {
		t.Fatal(err)
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	o := &bao{root: root, dsn: dsn, db: "db-" + id, kv: "kv-" + id, policy: "dy-" + id}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	o.pgHostIn = u.Host
	if h := os.Getenv("DISPATCHYARD_TEST_OPENBAO_POSTGRES_HOST"); h != "" {
		o.pgHostIn = h
	}
	pass, _ := u.User.Password()
	o.must(t, "POST", "sys/mounts/"+o.db, map[string]any{"type": "database"})
	t.Cleanup(func() { _ = root.do(context.Background(), "DELETE", "sys/mounts/"+o.db, "", nil, nil) })
	o.must(t, "POST", o.db+"/config/pg", map[string]any{
		"plugin_name":    "postgresql-database-plugin",
		"connection_url": "postgresql://{{username}}:{{password}}@" + o.pgHostIn + u.Path + "?sslmode=disable",
		"username":       u.User.Username(), "password": pass,
		"allowed_roles": "step", "verify_connection": true,
	})
	o.must(t, "POST", o.db+"/roles/step", map[string]any{
		"db_name":             "pg",
		"creation_statements": []string{`CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}';`},
		"default_ttl":         "1h", "max_ttl": "2h",
	})
	o.must(t, "POST", "sys/mounts/"+o.kv, map[string]any{"type": "kv", "options": map[string]string{"version": "2"}})
	t.Cleanup(func() { _ = root.do(context.Background(), "DELETE", "sys/mounts/"+o.kv, "", nil, nil) })
	o.must(t, "POST", o.kv+"/data/dispatchyard/postgres_password", map[string]any{"data": map[string]string{"value": "pg-pass"}})
	// The plugin's token may do what docs/plugins.md says, and no more.
	o.must(t, "PUT", "sys/policies/acl/"+o.policy, map[string]any{"policy": fmt.Sprintf(`
path "%s/creds/step" { capabilities = ["read"] }
path "%s/data/dispatchyard/*" { capabilities = ["read"] }
path "sys/wrapping/wrap" { capabilities = ["update"] }
path "sys/leases/revoke" { capabilities = ["update"] }
`, o.db, o.kv)})
	t.Cleanup(func() { _ = root.do(context.Background(), "DELETE", "sys/policies/acl/"+o.policy, "", nil, nil) })
	return o
}

func (o *bao) must(t *testing.T, method, path string, body any) {
	t.Helper()
	if err := o.root.do(t.Context(), method, path, "", body, nil); err != nil {
		t.Fatal(err)
	}
}

// pluginToken makes a token with the plugin's policy alone.
func (o *bao) pluginToken(t *testing.T) string {
	t.Helper()
	var out struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := o.root.do(t.Context(), "POST", "auth/token/create", "", map[string]any{
		"policies": []string{o.policy}, "no_default_policy": true, "ttl": "1h",
	}, &out); err != nil {
		t.Fatal(err)
	}
	return out.Auth.ClientToken
}

// startPlugin builds dispatchyard-openbao, signs it with its manifest,
// approves it with grants for o, and starts it through the plugin host.
func startPlugin(t *testing.T, o *bao) vaultv1.VaultClient {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "dispatchyard-openbao")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", program,
		"github.com/marcelomatao/dispatchyard/cmd/dispatchyard-openbao")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	bin, err := os.ReadFile(program) //nolint:gosec // built just now
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("dispatchyard-openbao.manifest.json", string(Manifest), 0o644)
	write("dispatchyard-openbao.sig", plugins.Sign(priv, bin, Manifest), 0o644)
	token := write("token", o.pluginToken(t), 0o600)
	pluginsDir, err := os.MkdirTemp("", "dyp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pluginsDir) })
	h := &plugins.Host{Dir: pluginsDir, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)), Approvals: plugins.Approvals{
		Publishers: []plugins.Publisher{{Name: "us", Key: base64.StdEncoding.EncodeToString(pub)}},
		Plugins: []plugins.Approval{{Name: "openbao", Publisher: "us", Program: program, Grants: map[string]string{
			"address":  o.root.base.String(),
			"token":    token,
			"accounts": `{"pg":"` + o.db + `/creds/step"}`,
			"secrets":  o.kv + "/dispatchyard",
		}}},
	}}
	p, err := h.Start(t.Context(), "openbao")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return vaultv1.NewVaultClient(p.Conn)
}

// unwrap trades a wrapped key for the key, as a step does.
func (o *bao) unwrap(ctx context.Context, wrapped string) (user, pass string, err error) {
	c, err := newClient(o.root.base.String(), wrapped)
	if err != nil {
		return "", "", err
	}
	var out struct {
		Data struct {
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"data"`
	}
	if err := c.do(ctx, "POST", "sys/wrapping/unwrap", "", nil, &out); err != nil {
		return "", "", err
	}
	return out.Data.Username, out.Data.Password, nil
}

// connects reports whether Postgres takes user and pass.
func (o *bao) connects(t *testing.T, user, pass string) bool {
	t.Helper()
	cfg, err := pgx.ParseConfig(o.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password, cfg.ConnectTimeout = user, pass, 5*time.Second
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return conn.Ping(t.Context()) == nil
}

// A key works once unwrapped, unwraps only once, and stops working when
// its lease ends and the broker revokes it.
func TestIntegrationAKeyStopsWorkingWhenItsLeaseEnds(t *testing.T) {
	o := newBao(t)
	v := startPlugin(t, o)
	r, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{LeaseId: "l1", Account: "pg", UnwrapWithinSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	user, pass, err := o.unwrap(t.Context(), r.GetWrapped())
	if err != nil {
		t.Fatal(err)
	}
	if !o.connects(t, user, pass) {
		t.Fatal("the key does not work while its lease runs")
	}
	if _, _, err := o.unwrap(t.Context(), r.GetWrapped()); err == nil {
		t.Error("the wrapped key unwrapped twice")
	}
	if _, err := v.RevokeKey(t.Context(), &vaultv1.RevokeKeyRequest{KeyId: r.GetKeyId()}); err != nil {
		t.Fatal(err)
	}
	if o.connects(t, user, pass) {
		t.Error("the key still works after its lease ended")
	}
}

func TestIntegrationTheBrokersSecretsComeFromOpenBao(t *testing.T) {
	o := newBao(t)
	v := startPlugin(t, o)
	r, err := v.ReadSecret(t.Context(), &vaultv1.ReadSecretRequest{Name: "postgres_password"})
	if err != nil || r.GetValue() != "pg-pass" {
		t.Fatalf("ReadSecret = %v, %v", r, err)
	}
	// The plugin's token reads the broker's secrets and no others.
	if _, err := v.IssueKey(t.Context(), &vaultv1.IssueKeyRequest{Account: "other"}); err == nil {
		t.Error("a key for an account with no engine")
	}
}
