// Package baotest sets up a real OpenBao for integration tests: its
// database engine making Postgres logins as the keys of a model account,
// a key/value store of the broker's secrets, and the vault plugin built,
// signed and approved in a plugins file.
package baotest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

// noKeepAlive leaves no connection open, which tests that check for
// leaked goroutines would count.
var noKeepAlive = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

// Account is the model account whose keys the database engine makes.
const Account = "pg"

// Bao is one test's part of an OpenBao: DISPATCHYARD_TEST_OPENBAO_ADDR,
// with a root token in DISPATCHYARD_TEST_OPENBAO_TOKEN, and Postgres from
// DISPATCHYARD_TEST_POSTGRES_DSN for its database engine to make logins
// in. DISPATCHYARD_TEST_OPENBAO_POSTGRES_HOST is Postgres's host:port as
// OpenBao reaches it, when that differs from the DSN's.
type Bao struct {
	Addr string
	// DSN is the Postgres the engine makes logins in.
	DSN string
	// DB and KV are the mounts of this test's engine and store; Policy is
	// the plugin's token's policy.
	DB, KV, Policy string
	root           string
}

// New sets up a Bao for t, which it skips when OpenBao is not set, and
// removes it when t ends. Its store holds the broker's secrets: secrets.
func New(t *testing.T, secrets map[string]string) *Bao {
	t.Helper()
	addr, root := os.Getenv("DISPATCHYARD_TEST_OPENBAO_ADDR"), os.Getenv("DISPATCHYARD_TEST_OPENBAO_TOKEN")
	dsn := os.Getenv("DISPATCHYARD_TEST_POSTGRES_DSN")
	if addr == "" || root == "" || dsn == "" {
		t.Skip("DISPATCHYARD_TEST_OPENBAO_ADDR, DISPATCHYARD_TEST_OPENBAO_TOKEN or DISPATCHYARD_TEST_POSTGRES_DSN is not set")
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	o := &Bao{Addr: addr, DSN: dsn, DB: "db-" + id, KV: "kv-" + id, Policy: "dy-" + id, root: root}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Host
	if h := os.Getenv("DISPATCHYARD_TEST_OPENBAO_POSTGRES_HOST"); h != "" {
		host = h
	}
	pass, _ := u.User.Password()
	o.Do(t, root, "POST", "sys/mounts/"+o.DB, map[string]any{"type": "database"}, nil)
	t.Cleanup(func() { o.cleanup("sys/mounts/" + o.DB) })
	o.Do(t, root, "POST", o.DB+"/config/pg", map[string]any{
		"plugin_name":    "postgresql-database-plugin",
		"connection_url": "postgresql://{{username}}:{{password}}@" + host + u.Path + "?sslmode=disable",
		"username":       u.User.Username(), "password": pass,
		"allowed_roles": "step", "verify_connection": true,
	}, nil)
	o.Do(t, root, "POST", o.DB+"/roles/step", map[string]any{
		"db_name":             "pg",
		"creation_statements": []string{`CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}';`},
		"default_ttl":         "1h", "max_ttl": "2h",
	}, nil)
	o.Do(t, root, "POST", "sys/mounts/"+o.KV, map[string]any{"type": "kv", "options": map[string]string{"version": "2"}}, nil)
	t.Cleanup(func() { o.cleanup("sys/mounts/" + o.KV) })
	for name, value := range secrets {
		o.Do(t, root, "POST", o.KV+"/data/dispatchyard/"+name, map[string]any{"data": map[string]string{"value": value}}, nil)
	}
	// The plugin's token may do what docs/vault.md says, and no more.
	o.Do(t, root, "PUT", "sys/policies/acl/"+o.Policy, map[string]any{"policy": fmt.Sprintf(`
path "%s/creds/step" { capabilities = ["read"] }
path "%s/data/dispatchyard/*" { capabilities = ["read"] }
path "sys/wrapping/wrap" { capabilities = ["update"] }
path "sys/leases/revoke/%s/creds/step/*" { capabilities = ["update"] }
`, o.DB, o.KV, o.DB)}, nil)
	t.Cleanup(func() { o.cleanup("sys/policies/acl/" + o.Policy) })
	return o
}

func (o *Bao) cleanup(path string) {
	_ = o.call(context.Background(), o.root, "DELETE", path, nil, nil)
}

// Do calls OpenBao's API as token, and fails t on an error.
func (o *Bao) Do(t *testing.T, token, method, path string, body, out any) {
	t.Helper()
	if err := o.call(t.Context(), token, method, path, body, out); err != nil {
		t.Fatal(err)
	}
}

func (o *Bao) call(ctx context.Context, token, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.Addr+"/v1/"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", token)
	resp, err := noKeepAlive.Do(req) //nolint:gosec // the test's own OpenBao
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// PluginToken makes a token with the plugin's policy alone.
func (o *Bao) PluginToken(t *testing.T) string {
	t.Helper()
	var out struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	o.Do(t, o.root, "POST", "auth/token/create", map[string]any{
		"policies": []string{o.Policy}, "no_default_policy": true, "ttl": "1h",
	}, &out)
	return out.Auth.ClientToken
}

// StepLogin lets steps sign in to o themselves, as docs/vault.md says, to
// read keys of the account, and takes that right from the plugin. It
// returns where the sign-in is mounted, its role, and an agent's token.
func (o *Bao) StepLogin(t *testing.T) (mount, role, token string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	mount, role = "jwt-"+o.Policy, "step"
	o.Do(t, o.root, "PUT", "sys/policies/acl/"+o.Policy, map[string]any{"policy": fmt.Sprintf(`
path "%s/data/dispatchyard/*" { capabilities = ["read"] }
path "sys/leases/revoke/%s/creds/step/*" { capabilities = ["update"] }
`, o.KV, o.DB)}, nil)
	o.Do(t, o.root, "PUT", "sys/policies/acl/"+o.Policy+"-step", map[string]any{
		"policy": fmt.Sprintf(`path "%s/creds/step" { capabilities = ["read"] }`, o.DB)}, nil)
	t.Cleanup(func() { o.cleanup("sys/policies/acl/" + o.Policy + "-step") })
	o.Do(t, o.root, "POST", "sys/auth/"+mount, map[string]any{"type": "jwt"}, nil)
	t.Cleanup(func() { o.cleanup("sys/auth/" + mount) })
	o.Do(t, o.root, "POST", "auth/"+mount+"/config", map[string]any{
		"jwt_validation_pubkeys": []string{string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}}, nil)
	o.Do(t, o.root, "POST", "auth/"+mount+"/role/"+role, map[string]any{
		"role_type": "jwt", "user_claim": "sub", "bound_audiences": []string{"openbao"}, "bound_subject": "build-bot",
		"token_policies": []string{o.Policy + "-step"}, "token_ttl": "1h", "token_max_ttl": "1h"}, nil)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, err = jwt.Signed(signer).Claims(jwt.Claims{Subject: "build-bot", Audience: jwt.Audience{"openbao"},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(10 * time.Minute))}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return mount, role, token
}

// Install builds dispatchyard-openbao into a new folder, signs it with its
// manifest, and approves it as "openbao" with grants for o in a plugins
// file there. It returns the plugins file and its approvals.
func (o *Bao) Install(t *testing.T) (string, plugins.Approvals) {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "dispatchyard-openbao")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", program, //nolint:gosec // into the test's own folder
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
	write := func(name string, body []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, mode); err != nil { //nolint:gosec // the test's own folder
			t.Fatal(err)
		}
		return p
	}
	write("dispatchyard-openbao.manifest.json", openbao.Manifest, 0o644)
	write("dispatchyard-openbao.sig", []byte(plugins.Sign(priv, bin, openbao.Manifest)), 0o644)
	a := plugins.Approvals{
		Publishers: []plugins.Publisher{{Name: "us", Key: base64.StdEncoding.EncodeToString(pub)}},
		Plugins: []plugins.Approval{{Name: "openbao", Publisher: "us", Program: program, Grants: map[string]string{
			"address":  o.Addr,
			"token":    write("token", []byte(o.PluginToken(t)), 0o600),
			"accounts": `{"` + Account + `":"` + o.DB + `/creds/step"}`,
			"secrets":  o.KV + "/dispatchyard",
			// Steps may get their keys either way; StepLogin takes this one.
			"keys_through_broker": "yes",
			"server":              strings.TrimPrefix(strings.TrimPrefix(o.Addr, "http://"), "https://"),
		}}},
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return write("plugins.json", b, 0o600), a
}

// PluginsDir returns a short folder for plugins, since a unix socket's
// path is short, removed when t ends.
func PluginsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dyp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Unwrap trades a wrapped key for the login it holds, as a step does.
func (o *Bao) Unwrap(ctx context.Context, wrapped string) (user, pass string, err error) {
	var out struct {
		Data struct {
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"data"`
	}
	if err := o.call(ctx, wrapped, "POST", "sys/wrapping/unwrap", nil, &out); err != nil {
		return "", "", err
	}
	return out.Data.Username, out.Data.Password, nil
}

// Connects reports whether Postgres takes the login user and pass.
func (o *Bao) Connects(t *testing.T, user, pass string) bool {
	t.Helper()
	cfg, err := pgx.ParseConfig(o.DSN)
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
