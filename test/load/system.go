package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// dsnEnv names the superuser DSN of the test Postgres, as for the tests.
const dsnEnv = "DISPATCHYARD_TEST_POSTGRES_DSN"

// publicURL is the address agents and people know the brokers by. It names
// this machine, as the agents' endpoint refuses any other name on a
// loopback address.
const publicURL = "https://localhost"

// policy gives small steps room for as many agents as the load has.
const policy = `{"floors": {"test": {"memory_bytes": 67108864, "disk_bytes": 1048576}}, "leases_per_agent": 100000,
	"leases_per_customer": 100000, "queued_per_agent": 100000, "queued_per_customer": 100000}`

// broker is a running dispatchyard server.
type broker struct {
	cmd  *exec.Cmd
	done chan struct{}
	addr string
	logs string
}

// startBroker starts binary server with args, its log in dir/name.log, and
// waits until it says that it listens.
func startBroker(ctx context.Context, dir, name, binary string, env []string, args ...string) (*broker, error) {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), binary, append([]string{"server"}, args...)...) //nolint:gosec // the program under test
	cmd.Env = append(env, "PATH="+os.Getenv("PATH"), "HOME="+dir)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b := &broker{cmd: cmd, done: make(chan struct{}), logs: filepath.Join(dir, name+".log")}
	listening := make(chan string, 1)
	go func() {
		defer close(b.done)
		// A day's request lines would fill the disk: only what is worse
		// than a warning is kept.
		f, err := os.Create(b.logs)
		if err != nil {
			f = nil
		}
		defer func() { _ = f.Close() }()
		scan := bufio.NewScanner(stderr)
		scan.Buffer(nil, 1<<20)
		for scan.Scan() {
			var line struct {
				Level, Msg string
				Addr       string `json:"https_addr"`
			}
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line.Addr
			}
			if line.Level != "INFO" && f != nil {
				_, _ = f.WriteString(scan.Text() + "\n")
			}
		}
	}()
	select {
	case b.addr = <-listening:
		return b, nil
	case <-b.done:
		_ = cmd.Wait()
		text, _ := os.ReadFile(b.logs)
		return nil, fmt.Errorf("the broker %s ended: %s", name, text)
	case <-time.After(time.Minute):
		return nil, errors.Join(fmt.Errorf("the broker %s does not listen", name), b.stop())
	}
}

// stop stops the broker, and fails if it did not end cleanly or had errors.
// A nil broker, as a start that failed returns, has nothing to stop.
func (b *broker) stop() error {
	if b == nil {
		return nil
	}
	if err := b.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("a broker had ended before the run did: %w", err)
	}
	<-b.done
	if err := b.cmd.Wait(); err != nil {
		return fmt.Errorf("a broker did not stop cleanly: %w", err)
	}
	text, err := os.ReadFile(b.logs)
	if err != nil {
		return err
	}
	worst, n := "", 0
	for line := range strings.Lines(string(text)) {
		if strings.Contains(line, `"level":"ERROR"`) {
			if n++; n == 1 {
				worst = line
			}
		}
	}
	if n > 0 {
		return fmt.Errorf("a broker logged %d errors, first %.500s", n, worst)
	}
	return nil
}

// answerKey writes a new key to path and returns what agents pin.
func answerKey(path string) (verify.Key, error) {
	seed := make([]byte, ed25519.SeedSize)
	_, _ = rand.Read(seed)
	if err := os.WriteFile(path, seed, 0o600); err != nil {
		return verify.Key{}, err
	}
	pub, _ := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	return verify.Key{ID: verify.KeyID(pub), PublicKey: pub}, nil
}

// startLocal starts one local-mode broker on SQLite, whose machine is this
// computer.
func startLocal(ctx context.Context, dir, binary string, _ Targets) (*yard, error) {
	data, policyFile, settings := filepath.Join(dir, "data"), filepath.Join(dir, "leases.json"), filepath.Join(dir, "settings.json")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	key, err := answerKey(filepath.Join(data, "answer.key"))
	if err != nil {
		return nil, err
	}
	s, _ := json.Marshal(map[string]string{"mode": "local", "data_dir": data, "lease_policy_file": policyFile})
	for path, body := range map[string]string{policyFile: policy, settings: string(s)} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return nil, err
		}
	}
	admin, mcp := filepath.Join(dir, "run", "a.sock"), filepath.Join(dir, "run", "m.sock")
	start := func(ctx context.Context) (*broker, error) {
		return startBroker(ctx, dir, "local", binary, nil, "--config", settings, "--socket", admin, "--mcp-socket", mcp,
			"--machine", "load", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "")
	}
	b, err := start(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient("unix:"+admin, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, errors.Join(err, b.stop())
	}
	at := dispatchyard.Socket(mcp)
	return &yard{
		what: "one local broker on SQLite", key: key, brokers: map[string]int{"local": b.cmd.Process.Pid},
		agent:  func(int) (dispatchyard.Endpoint, string) { return at, "local" },
		people: map[string]adminv1.AdminServiceClient{"local": adminv1.NewAdminServiceClient(conn)},
		events: func(context.Context) (uint64, error) { return 0, errors.New("not counted") },
		again: func(ctx context.Context) (dispatchyard.Endpoint, error) {
			err := b.stop()
			if err == nil {
				b, err = start(ctx)
			}
			return at, err
		},
		stop: func() error { return errors.Join(conn.Close(), b.stop()) },
	}, nil
}

// startCluster starts two brokers on one Postgres schema, with fakes of the
// sign-in provider and the agents' authorization server, and reports the
// machines' room in place of their node agents.
func startCluster(ctx context.Context, dir, binary string, t Targets) (_ *yard, err error) {
	var undo []func() error
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				err = errors.Join(err, undo[i]())
			}
		}
	}()
	dsn, schema, drop, err := makeSchema(ctx, dir, binary)
	if err != nil {
		return nil, err
	}
	undo = append(undo, drop)
	ca, err := newAuthority(dir)
	if err != nil {
		return nil, err
	}
	idp, err := startProvider(ca)
	if err != nil {
		return nil, err
	}
	undo = append(undo, func() error { idp.close(); return nil })
	key, err := answerKey(filepath.Join(dir, "answer.key"))
	if err != nil {
		return nil, err
	}
	settings, err := clusterSettings(ctx, dir, binary, dsn, schema, ca, idp, t)
	if err != nil {
		return nil, err
	}
	y := &yard{what: "two brokers on Postgres", key: key, brokers: map[string]int{}, people: map[string]adminv1.AdminServiceClient{}}
	var bases []*http.Client
	var addrs []string
	start := func(ctx context.Context, name string) (*broker, *http.Client, error) {
		b, err := startBroker(ctx, dir, name, binary, []string{"SSL_CERT_FILE=" + ca.file}, "--config", settings)
		if err != nil {
			return nil, nil, err
		}
		undo = append(undo, b.stop)
		// Everyone knows the brokers by one address, as behind a balancer.
		return b, &http.Client{Transport: &http.Transport{
			TLSClientConfig: ca.trust(), ForceAttemptHTTP2: true, MaxIdleConnsPerHost: t.agents(),
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, b.addr)
			},
		}}, nil
	}
	for _, name := range []string{"broker-1", "broker-2"} {
		b, base, err := start(ctx, name)
		if err != nil {
			return nil, err
		}
		y.brokers[name] = b.cmd.Process.Pid
		addrs, bases = append(addrs, b.addr), append(bases, base)
	}
	y.again = func(ctx context.Context) (dispatchyard.Endpoint, error) {
		_, base, err := start(ctx, "broker-3")
		return dispatchyard.HTTPS(publicURL+"/mcp", idp.agent(botName(0)), base), err
	}
	y.agent = func(i int) (dispatchyard.Endpoint, string) {
		return dispatchyard.HTTPS(publicURL+"/mcp", idp.agent(botName(i)), bases[i%len(bases)]), customerOf(i, t)
	}
	for i := range t.Customers {
		conn, err := grpc.NewClient("passthrough:///localhost",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addrs[i%len(addrs)])
			}),
			grpc.WithTransportCredentials(credentials.NewTLS(ca.trust())), grpc.WithPerRPCCredentials(idp))
		if err != nil {
			return nil, err
		}
		undo = append(undo, conn.Close)
		y.people[customerOf(i, t)] = adminv1.NewAdminServiceClient(conn)
	}
	reports, events, err := reportMachines(ctx, dsn, schema, t)
	if err != nil {
		return nil, err
	}
	undo = append(undo, reports)
	y.events = events
	y.stop = func() error {
		var errs []error
		for i := len(undo) - 1; i >= 0; i-- {
			errs = append(errs, undo[i]())
		}
		return errors.Join(errs...)
	}
	return y, nil
}

func botName(i int) string               { return "bot-" + strconv.Itoa(i) }
func customerOf(i int, t Targets) string { return "customer-" + strconv.Itoa(i%t.Customers) }

// clusterSettings writes the settings and the files they name.
func clusterSettings(ctx context.Context, dir, binary, dsn, schema string, ca *authority, idp *provider, t Targets) (string, error) {
	in := func(name string) string { return filepath.Join(dir, name) }
	type agent struct {
		Name     string `json:"name"`
		Issuer   string `json:"issuer"`
		ClientID string `json:"client_id"`
		Owner    string `json:"owner"`
		Customer string `json:"customer"`
	}
	var agents []agent
	for i := range t.agents() {
		agents = append(agents, agent{botName(i), idp.url, botName(i), "ops", customerOf(i, t)})
	}
	registry, err := json.Marshal(map[string]any{"agents": agents})
	if err != nil {
		return "", err
	}
	master := make([]byte, 32)
	_, _ = rand.Read(master)
	certFile, keyFile, err := ca.issue(dir, "broker", "localhost")
	if err != nil {
		return "", err
	}
	settings, err := json.Marshal(map[string]string{
		"mode": "cluster", "postgres_dsn": dsn, "postgres_schema": schema, "listen": "127.0.0.1:0",
		"tls_cert_file": certFile, "tls_key_file": keyFile, "oidc_issuer": idp.url, "oidc_client_id": clientID,
		"oidc_client_secret_file": in("client-secret"), "public_url": publicURL, "roles_file": in("roles.json"),
		"mcp_resource": publicURL + "/mcp", "agent_auth_servers": idp.url, "agents_file": in("agents.json"),
		"lease_policy_file": in("leases.json"), "master_key_file": in("master.key"), "answer_key_file": in("answer.key"),
		"keys_dir": in("keys"), "checkpoint_key_file": in("checkpoint.key"), "checkpoint_dir": in("checkpoints"),
	})
	if err != nil {
		return "", err
	}
	for name, body := range map[string][]byte{
		"agents.json": registry, "leases.json": []byte(policy), "master.key": master, "client-secret": []byte(rand.Text()),
		"roles.json": []byte(`{"groups": [{"group": "people", "roles": ["operator"], "max_level": "D"}]}`), "settings.json": settings,
	} {
		if err := os.WriteFile(in(name), body, 0o600); err != nil {
			return "", err
		}
	}
	if out, err := exec.CommandContext(ctx, binary, "keys", "checkpoint", "--out", in("checkpoint.key")).CombinedOutput(); err != nil { //nolint:gosec // the program under test
		return "", fmt.Errorf("keys checkpoint: %w: %s", err, out)
	}
	return in("settings.json"), nil
}

// makeSchema makes a schema for the run in the test Postgres, with an owner
// and an app role of its own, each with a random password, set up by the binary's migrate, and returns
// the app role's DSN and what drops them all.
func makeSchema(ctx context.Context, dir, binary string) (dsn, schema string, drop func() error, err error) {
	given := os.Getenv(dsnEnv)
	if given == "" {
		return "", "", nil, fmt.Errorf("%s is not set: run make pg-up and eval \"$(make -s pg-env)\", or give -local", dsnEnv)
	}
	cfg, err := pgx.ParseConfig(given)
	if err != nil {
		return "", "", nil, errors.New(dsnEnv + " is not a DSN")
	}
	super, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", "", nil, err
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	schema = "dy_load_" + hex.EncodeToString(suffix)
	owner, app := schema+"_owner", schema+"_app"
	id := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	drop = func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		var errs []error
		for _, sql := range []string{"DROP SCHEMA IF EXISTS " + id(schema) + " CASCADE", "DROP ROLE IF EXISTS " + id(app), "DROP ROLE IF EXISTS " + id(owner)} {
			_, err := super.Exec(ctx, sql)
			errs = append(errs, err)
		}
		return errors.Join(append(errs, super.Close(ctx))...)
	}
	password := map[string]string{owner: rand.Text(), app: rand.Text()} // letters and digits alone
	for _, sql := range []string{"CREATE ROLE " + id(owner) + " LOGIN PASSWORD '" + password[owner] + "'",
		"CREATE ROLE " + id(app) + " LOGIN PASSWORD '" + password[app] + "'",
		"CREATE SCHEMA " + id(schema) + " AUTHORIZATION " + id(owner)} {
		if _, err := super.Exec(ctx, sql); err != nil {
			return "", "", nil, errors.Join(err, drop())
		}
	}
	as := func(role string) string {
		return "postgres://" + role + ":" + password[role] + "@" + net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))) + "/" + cfg.Database + "?sslmode=disable"
	}
	file := filepath.Join(dir, "owner-dsn")
	if err := os.WriteFile(file, []byte(as(owner)), 0o600); err != nil {
		return "", "", nil, errors.Join(err, drop())
	}
	out, err := exec.CommandContext(ctx, binary, "migrate", "--postgres-schema", schema, "--app-role", app, "--postgres-dsn-file", file).CombinedOutput() //nolint:gosec // the program under test
	if err != nil {
		return "", "", nil, errors.Join(fmt.Errorf("migrate: %w: %s", err, out), drop())
	}
	return as(app), schema, drop, nil
}

// reportMachines reports the machines' room into the log as their node
// agents' reports end there, every 15 seconds, and counts the log's events.
func reportMachines(ctx context.Context, dsn, schema string, t Targets) (stop func() error, events func(context.Context) (uint64, error), err error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, nil, err
	}
	store, err := postgres.New(ctx, pool, schema)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	to := resource.NewService(store, time.Now)
	report := func(ctx context.Context) error {
		for c := range t.Customers {
			for m := range t.Machines {
				name := "machine-" + strconv.Itoa(m)
				room := resource.Amount{Total: 1 << 40, Free: 1 << 40}
				if err := to.ReportMachine(ctx, eventlog.CustomerID(customerOf(c, t)), "machine:"+name, resource.Machine{Name: name, Memory: room, Disk: room}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := report(ctx); err != nil {
		store.Close()
		pool.Close()
		return nil, nil, err
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan error, 1)
	go func() {
		var first error
		for wait(run, 15*time.Second) {
			if err := report(run); err != nil && run.Err() == nil && first == nil {
				first = fmt.Errorf("report the machines: %w", err)
			}
		}
		done <- first
	}()
	stop = func() error {
		cancel()
		err := <-done
		store.Close()
		pool.Close()
		return err
	}
	return stop, func(ctx context.Context) (uint64, error) {
		var all uint64
		for c := range t.Customers {
			head, err := store.Head(ctx, eventlog.CustomerID(customerOf(c, t)))
			if err != nil {
				return 0, err
			}
			all += head.Seq
		}
		return all, nil
	}, nil
}
