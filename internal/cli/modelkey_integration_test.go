//go:build integration && linux

package cli

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao/baotest"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/server"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// brokerHelperSettings is what the test below passes to the broker it
// starts in a process of its own.
type brokerHelperSettings struct {
	DSN, Schema, PluginsFile, PluginsDir, VaultAddress, Dir string
}

// brokerHelperReady is what that broker prints once it serves.
type brokerHelperReady struct {
	Base, CA, BuildBot, DocsBot string
}

// TestModelKeyBrokerHelperProcess is a cluster broker with the vault
// plugin, in a process of its own for the test below, which reads its
// memory; it does nothing in a plain test run. It serves until its stdin
// closes, logging to stderr.
func TestModelKeyBrokerHelperProcess(t *testing.T) {
	if os.Getenv("DY_BROKER_HELPER") != "1" {
		return
	}
	var hs brokerHelperSettings
	if err := json.Unmarshal([]byte(os.Getenv("DY_BROKER_SETTINGS")), &hs); err != nil {
		t.Fatal(err)
	}
	if _, err := sealing.GenerateMasterKey(filepath.Join(hs.Dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := answer.GenerateKeyFile(filepath.Join(hs.Dir, "answer.key")); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: hs.DSN, PostgresSchema: hs.Schema,
		MasterKeyFile: filepath.Join(hs.Dir, "master.key"), KeysDir: filepath.Join(hs.Dir, "keys"),
		AnswerKeyFile: filepath.Join(hs.Dir, "answer.key"),
		PluginsFile:   hs.PluginsFile, PluginsDir: hs.PluginsDir, VaultPlugin: "openbao", VaultAddress: hs.VaultAddress,
	}
	vault, err := openVault(t.Context(), s, pluginPlace{file: s.PluginsFile, dir: s.PluginsDir, sandbox: testSandbox()},
		slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vault.close)
	sessions, _, closeSessions, err := openClusterSessions(t.Context(), s, vault)
	if err != nil {
		t.Fatal(err)
	}
	c := startTestClusterWith(t, sessions, server.Checkpoints{}, func(cfg *server.ClusterConfig) {
		cfg.Logger = observe.NewLogger(os.Stderr, nil)
		docs := cfg.Agents.Agents[0]
		docs.Name, docs.ClientID = "docs-bot", "docs-bot"
		cfg.Agents.Agents = append(cfg.Agents.Agents, docs)
	})
	closeAfter(t, c, closeSessions)
	ca := filepath.Join(hs.Dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(brokerHelperReady{
		Base: strings.TrimSuffix(c.resource, "/mcp"), CA: ca,
		BuildBot: c.token(t, "build-bot"), DocsBot: c.token(t, "docs-bot"),
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// A model call's key reaches its step and nothing else: the step gets it
// in its environment and it works; another agent can neither start the
// lease nor get its key; the key is in neither the broker's database, nor
// its log, nor its memory; and it stops working once the lease is
// released.
func TestIntegrationAModelCallsKeyReachesOnlyItsStep(t *testing.T) {
	o := baotest.New(t, nil)
	pluginsFile, _ := o.Install(t)
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	if err := resource.NewService(openAppLog(t, appDSN, schema), nil).ReportAccount(t.Context(), "acme", "test",
		resource.Account{Name: baotest.Account, Provider: "postgres", Quotas: []resource.Quota{
			{Name: "logins", Limit: 100, ResetsAt: time.Now().Add(time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	b := startBrokerProcess(t, brokerHelperSettings{DSN: appDSN, Schema: schema, PluginsFile: pluginsFile,
		PluginsDir: baotest.PluginsDir(t), VaultAddress: o.Addr, Dir: t.TempDir()})

	agent := connectAgent(t, b.Base+"/mcp", b.BuildBot, b.transport)
	session := callTool(t, agent, "register", map[string]any{})["session_id"].(string)
	l := callTool(t, agent, "request_lease", map[string]any{
		"session_id": session, "kind": "model_call", "repo": "github.com/acme/app", "command": "make eval",
	})
	id, _ := l["lease_id"].(string)
	if l["state"] != "granted" {
		t.Fatalf("request_lease: %v, want granted", l)
	}
	if code, body := b.start(t, b.DocsBot, id); code != http.StatusNotFound || strings.Contains(body, "wrapped") {
		t.Errorf("docs-bot's start of build-bot's lease: %d %s, want 404", code, body)
	}

	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte(b.BuildBot), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := execInAProcess(t, "--lease", id, "--broker", b.Base, "--token-file", tok, "--ca-file", b.CA, "--key-from-broker", "--", "env")
	user, pass := envValue(out, "DISPATCHYARD_KEY_USERNAME"), envValue(out, "DISPATCHYARD_KEY_PASSWORD")
	if code != 0 || user == "" || len(pass) < 8 {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
	if !o.Connects(t, user, pass) {
		t.Fatal("the step's key does not open the model account")
	}
	if code, _ := b.start(t, b.BuildBot, id); code != http.StatusConflict {
		t.Errorf("a second start: %d, want 409", code)
	}

	// The key is nowhere the broker keeps or shows anything.
	if dbHolds(t, schema, pass) {
		t.Error("the broker's database holds the key")
	}
	if strings.Contains(b.log(), pass) {
		t.Error("the broker's log holds the key")
	}
	if !memoryHolds(t, b.cmd.Process.Pid, []byte(b.DocsBot)) {
		t.Fatal("the broker's memory dump misses what it surely holds: the dump does not work")
	}
	if memoryHolds(t, b.cmd.Process.Pid, []byte(pass)) {
		t.Error("the broker's memory holds the key")
	}

	callTool(t, agent, "release", map[string]any{"lease_id": id})
	deadline := time.Now().Add(30 * time.Second)
	for o.Connects(t, user, pass) {
		if time.Now().After(deadline) {
			t.Fatal("the key still works 30s after its lease was released")
		}
		time.Sleep(time.Second)
	}
	if !dbHolds(t, schema, "dev.dispatchyard.lease.key_revoked") {
		t.Error("the log records no revoke of the key")
	}
}

// A step that signs in to the vault itself gets a key that the broker
// could not have got: the plugin's token may not read one. The broker is
// told its id alone, and still revokes it once the lease is released.
func TestIntegrationAStepGetsItsKeyFromTheVaultItself(t *testing.T) {
	o := baotest.New(t, nil)
	pluginsFile, _ := o.Install(t)
	mount, role, vaultToken := o.StepLogin(t)
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	if err := resource.NewService(openAppLog(t, appDSN, schema), nil).ReportAccount(t.Context(), "acme", "test",
		resource.Account{Name: baotest.Account, Provider: "postgres", Quotas: []resource.Quota{
			{Name: "logins", Limit: 100, ResetsAt: time.Now().Add(time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	b := startBrokerProcess(t, brokerHelperSettings{DSN: appDSN, Schema: schema, PluginsFile: pluginsFile,
		PluginsDir: baotest.PluginsDir(t), VaultAddress: o.Addr, Dir: t.TempDir()})
	agent := connectAgent(t, b.Base+"/mcp", b.BuildBot, b.transport)
	session := callTool(t, agent, "register", map[string]any{})["session_id"].(string)
	l := callTool(t, agent, "request_lease", map[string]any{
		"session_id": session, "kind": "model_call", "repo": "github.com/acme/app", "command": "make eval",
	})
	id, _ := l["lease_id"].(string)
	if l["state"] != "granted" {
		t.Fatalf("request_lease: %v, want granted", l)
	}
	if code, body := b.start(t, b.BuildBot, id); code != http.StatusServiceUnavailable {
		t.Errorf("a key through the broker: %d %s, want 503", code, body)
	}

	dir := t.TempDir()
	tok, vtok := filepath.Join(dir, "token"), filepath.Join(dir, "vault-token")
	for p, v := range map[string]string{tok: b.BuildBot, vtok: vaultToken} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, code := execInAProcess(t, "--lease", id, "--broker", b.Base, "--token-file", tok, "--ca-file", b.CA,
		"--vault", o.Addr, "--vault-key", o.DB+"/creds/step", "--vault-token-file", vtok,
		"--vault-mount", mount, "--vault-role", role, "--", "env")
	user, pass := envValue(out, "DISPATCHYARD_KEY_USERNAME"), envValue(out, "DISPATCHYARD_KEY_PASSWORD")
	if code != 0 || user == "" || len(pass) < 8 {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
	if !o.Connects(t, user, pass) {
		t.Fatal("the step's key does not open the model account")
	}
	if dbHolds(t, schema, pass) || strings.Contains(b.log(), pass) || memoryHolds(t, b.cmd.Process.Pid, []byte(pass)) {
		t.Error("the broker holds the key")
	}
	callTool(t, agent, "release", map[string]any{"lease_id": id})
	deadline := time.Now().Add(30 * time.Second)
	for o.Connects(t, user, pass) {
		if time.Now().After(deadline) {
			t.Fatal("the key still works 30s after its lease was released")
		}
		time.Sleep(time.Second)
	}
}

// brokerProcess is the broker of TestModelKeyBrokerHelperProcess.
type brokerProcess struct {
	brokerHelperReady
	cmd       *exec.Cmd
	transport http.RoundTripper
	mu        sync.Mutex
	stderr    bytes.Buffer
}

func startBrokerProcess(t *testing.T, hs brokerHelperSettings) *brokerProcess {
	t.Helper()
	settings, err := json.Marshal(hs)
	if err != nil {
		t.Fatal(err)
	}
	b := &brokerProcess{}
	b.cmd = exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestModelKeyBrokerHelperProcess$") //nolint:gosec // the test binary
	b.cmd.Env = append(os.Environ(), "DY_BROKER_HELPER=1", "DY_BROKER_SETTINGS="+string(settings))
	b.cmd.Stderr = writerFunc(func(p []byte) (int, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.stderr.Write(p)
	})
	stdin, err := b.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := b.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = b.cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &b.brokerHelperReady) != nil {
		t.Fatalf("the broker did not start: %v %s\n%s", err, line, b.log())
	}
	pemBytes, err := os.ReadFile(b.CA)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pemBytes)
	b.transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	return b
}

func (b *brokerProcess) log() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stderr.String()
}

// start posts a start of lease id with token, and returns the answer.
func (b *brokerProcess) start(t *testing.T, token, id string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.Base+mcptransport.LeaseStartPath,
		strings.NewReader(`{"lease_id":"`+id+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Transport: b.transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// envValue returns the value of name in env's output.
func envValue(out, name string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			return v
		}
	}
	return ""
}

// dbHolds reports whether any row of any table in schema holds s, as text
// or in a bytea column, read as the superuser the tests connect as, whom
// row-level security does not bind.
func dbHolds(t *testing.T, schema, s string) bool {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), os.Getenv(testDSNEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	rows, err := conn.Query(t.Context(), "SELECT table_name FROM information_schema.tables WHERE table_schema = $1", schema)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("the schema's tables: %v, %v", tables, err)
	}
	for _, table := range tables {
		var n int
		q := fmt.Sprintf("SELECT count(*) FROM %s t WHERE strpos(t::text, $1) > 0 OR strpos(t::text, $2) > 0",
			pgx.Identifier{schema, table}.Sanitize())
		if err := conn.QueryRow(t.Context(), q, s, hex.EncodeToString([]byte(s))).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n > 0 {
			return true
		}
	}
	return false
}

// memoryHolds reports whether the readable memory of process pid, a child
// of this one, holds needle.
func memoryHolds(t *testing.T, pid int, needle []byte) bool {
	t.Helper()
	maps, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "maps"))
	if err != nil {
		t.Fatal(err)
	}
	mem, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	const chunk = 1 << 20
	buf := make([]byte, chunk+len(needle))
	for line := range strings.SplitSeq(strings.TrimSpace(string(maps)), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[1][0] != 'r' || strings.HasSuffix(line, "[vvar]") || strings.HasSuffix(line, "[vsyscall]") {
			continue
		}
		lo, hi, _ := strings.Cut(f[0], "-")
		start, err1 := strconv.ParseUint(lo, 16, 64)
		end, err2 := strconv.ParseUint(hi, 16, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		for off := start; off < end; off += chunk {
			n := min(uint64(len(buf)), end-off)
			got, _ := mem.ReadAt(buf[:n], int64(off)) //nolint:gosec // addresses from maps fit in int64
			if bytes.Contains(buf[:got], needle) {
				return true
			}
		}
	}
	return false
}
