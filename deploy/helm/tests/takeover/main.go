// Command takeover is the install test's drill of P2-21: two brokers on
// one Postgres, the leader removed while it grants leases, and a check in
// the log that the standby took over and that no lease was granted twice.
//
// test-install.sh runs it inside the kind node, which resolves the
// release's Services through /etc/hosts. It is, in one process:
//   - the agents' authorization server, at --issuer: its metadata and
//     signing key, which the brokers fetch, and the tokens it signs for
//     the agent build-bot;
//   - a person signing in through Dex's mock connector, as an admin, who
//     makes a join code for the node;
//   - the node: it runs `dispatchyard node join` and then the node agent,
//     which reports the node's room;
//   - the agent: it asks for more leases than the customer may hold at
//     once, releases each one as it is granted, and, after the third
//     release, force-deletes the leading broker's pod, so the next grants
//     are the sweep's of whichever broker leads next.
//
// It reads the log and the leader's row in Postgres as the app role, and
// fails unless every lease was granted exactly once, no more leases held
// room at once than the policy allows, the leader changed and its term
// went up, and a lease was granted after the leader was removed.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

type options struct {
	broker, machines, issuer, listen    string
	caFile, certFile, keyFile           string
	answerKeyFile, binary, nodeDir      string
	postgresDSN, customer, agentName    string
	namespace, kubeconfig               string
	leases, perCustomer, releasesBefore int
	deadline                            time.Duration
}

func main() {
	var o options
	flag.StringVar(&o.broker, "broker", "https://dispatchyard.dy.svc", "the brokers' public URL")
	flag.StringVar(&o.machines, "machines", "https://dispatchyard.dy.svc:8444", "the brokers' machines' address")
	flag.StringVar(&o.issuer, "issuer", "https://agent-as.dy-deps.svc:9445", "this authorization server's issuer URL")
	flag.StringVar(&o.listen, "listen", ":9445", "where the authorization server listens")
	flag.StringVar(&o.caFile, "ca", "/work/ca.crt", "the test CA's certificate")
	flag.StringVar(&o.certFile, "cert", "/work/agent-as.crt", "the authorization server's certificate")
	flag.StringVar(&o.keyFile, "key", "/work/agent-as.key", "the authorization server's TLS key")
	flag.StringVar(&o.answerKeyFile, "answer-key", "/work/answer.key", "the brokers' answer key seed, whose public half the agent trusts")
	flag.StringVar(&o.binary, "binary", "/work/dispatchyard", "the dispatchyard binary, for the node agent")
	flag.StringVar(&o.nodeDir, "node-dir", "/work/node", "the node agent's folder")
	flag.StringVar(&o.postgresDSN, "postgres", "", "a Postgres URL as the app role, to read the log and the leader's row")
	flag.StringVar(&o.customer, "customer", "acme", "the agent's customer")
	flag.StringVar(&o.agentName, "agent", "build-bot", "the registered agent, its client id")
	flag.StringVar(&o.namespace, "namespace", "dy", "the brokers' namespace")
	flag.StringVar(&o.kubeconfig, "kubeconfig", "/etc/kubernetes/admin.conf", "kubectl's configuration")
	flag.IntVar(&o.leases, "leases", 8, "how many leases the agent asks for")
	flag.IntVar(&o.perCustomer, "per-customer", 2, "how many leases the policy lets the customer hold at once")
	flag.IntVar(&o.releasesBefore, "releases-before", 3, "how many releases come before the leader is removed")
	flag.DurationVar(&o.deadline, "deadline", 5*time.Minute, "how long the drill may take")
	flag.Parse()
	log.SetFlags(log.Ltime)
	ctx, cancel := context.WithTimeout(context.Background(), o.deadline)
	defer cancel()
	if err := run(ctx, o); err != nil {
		log.Printf("takeover: FAILED: %v", err)
		os.Exit(1)
	}
	log.Print("takeover: all passed")
}

func run(ctx context.Context, o options) error {
	roots, err := pool(o.caFile)
	if err != nil {
		return err
	}
	httpc := &http.Client{Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	as, err := startAS(o)
	if err != nil {
		return err
	}
	logs, err := openLog(ctx, o)
	if err != nil {
		return err
	}
	defer logs.close(ctx)

	step("the agent registers")
	trusted, err := answerKey(o.answerKeyFile)
	if err != nil {
		return err
	}
	resourceURL := o.broker + "/mcp"
	client, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint:    dispatchyard.HTTPS(resourceURL, as.tokens(o.agentName, resourceURL), httpc),
		TrustedKeys: []verify.Key{trusted},
		Backoff:     dispatchyard.Backoff{Initial: 200 * time.Millisecond, Max: 2 * time.Second},
	})
	if err != nil {
		return fmt.Errorf("connect the agent: %w", err)
	}
	defer client.Close() //nolint:errcheck // the drill is over
	sess, err := client.Register(ctx, dispatchyard.RegisterInput{Label: "takeover drill"})
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	go heartbeat(ctx, client, sess)

	step("an admin makes a join code, and the node joins and reports")
	code, err := joinCode(ctx, o, roots)
	if err != nil {
		return err
	}
	stopNode, err := startNode(ctx, o, code)
	if err != nil {
		return err
	}
	defer stopNode()
	if err := logs.waitFor(ctx, func(e eventlog.Event) bool { return e.Type == resource.TypeMachineReported }); err != nil {
		return fmt.Errorf("no machine reported: %w", err)
	}

	step(fmt.Sprintf("the agent asks for %d leases; the customer may hold %d", o.leases, o.perCustomer))
	ids := make(map[string]bool, o.leases)
	for range o.leases {
		l, err := client.RequestLease(ctx, dispatchyard.RequestLeaseInput{SessionID: sess.ID, Kind: "test",
			Repo: "example/takeover", Command: "make test", Estimate: &dispatchyard.Amounts{MemoryBytes: 1 << 20}})
		if err != nil {
			return fmt.Errorf("request a lease: %w", err)
		}
		log.Printf("lease %s: %s %s", l.ID, l.State, l.Reason)
		ids[l.ID] = true
	}

	step("each lease is released once granted; the leader goes after the third")
	removed, err := drill(ctx, o, client, logs, ids)
	if err != nil {
		return err
	}

	step("the log")
	return check(ctx, o, logs, ids, removed)
}

func step(s string) { log.Printf("── %s ──", s) }

func pool(caFile string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(caFile) //nolint:gosec // a test's own file
	if err != nil {
		return nil, err
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no certificate", caFile)
	}
	return p, nil
}

func answerKey(path string) (verify.Key, error) {
	seed, err := os.ReadFile(path) //nolint:gosec // a test's own file
	if err != nil {
		return verify.Key{}, err
	}
	if len(seed) != ed25519.SeedSize {
		return verify.Key{}, fmt.Errorf("%s is %d bytes, want %d", path, len(seed), ed25519.SeedSize)
	}
	pub, _ := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	return verify.Key{ID: verify.KeyID(pub), PublicKey: pub}, nil
}

// as is the agents' authorization server: its metadata and key over TLS,
// and tokens it signs here.
type as struct {
	issuer string
	key    jose.JSONWebKey
}

func startAS(o options) (*as, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	a := &as{issuer: o.issuer, key: jose.JSONWebKey{Key: k, KeyID: "takeover-1", Algorithm: string(jose.ES256), Use: "sig"}}
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": a.issuer, "jwks_uri": a.issuer + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{a.key.Public()}})
	})
	srv := &http.Server{Addr: o.listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServeTLS(o.certFile, o.keyFile); !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("takeover: FAILED: the authorization server: %v", err)
		}
	}()
	return a, nil
}

type tokenSource struct {
	as               *as
	client, audience string
}

// Token signs a fresh five-minute access token, as the e2e tests' server does.
func (t tokenSource) Token() (*oauth2.Token, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: t.as.key},
		(&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": t.as.issuer, "sub": t.client, "client_id": t.client, "aud": t.audience,
		"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": rand.Text(),
	}).Serialize()
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{AccessToken: raw, TokenType: "Bearer", Expiry: now.Add(4 * time.Minute)}, nil
}

func (a *as) tokens(client, audience string) oauth2.TokenSource {
	return oauth2.ReuseTokenSource(nil, tokenSource{as: a, client: client, audience: audience})
}

func heartbeat(ctx context.Context, c *dispatchyard.Client, s dispatchyard.Session) {
	every := time.Duration(max(s.HeartbeatSeconds/3, 1)) * time.Second
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := c.Heartbeat(ctx, dispatchyard.HeartbeatInput{SessionID: s.ID, Doing: "the takeover drill"}); err != nil {
				log.Printf("heartbeat: %v", err)
			}
		}
	}
}

var (
	tokenField = regexp.MustCompile(`name="token" value="([^"]+)"`)
	codeLine   = regexp.MustCompile(`dispatchyard node join --code (\S+) --broker`)
)

// joinCode signs in through Dex's mock connector, whose person is in the
// group the test maps to admin, and makes a join code for the node.
func joinCode(ctx context.Context, o options, roots *x509.CertPool) (string, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", err
	}
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	page := o.broker + "/board/machines/join?" + url.Values{"customer": {o.customer}}.Encode()
	body, err := fetch(ctx, c, http.MethodGet, page, nil)
	if err != nil {
		return "", fmt.Errorf("sign in and open the join form: %w", err)
	}
	m := tokenField.FindStringSubmatch(body)
	if m == nil {
		return "", fmt.Errorf("the join form has no form token: %.400s", body)
	}
	form := url.Values{"token": {html.UnescapeString(m[1])}, "machine": {"kind-node"}}
	body, err = fetch(ctx, c, http.MethodPost, page, form)
	if err != nil {
		return "", fmt.Errorf("make the join code: %w", err)
	}
	m = codeLine.FindStringSubmatch(body)
	if m == nil {
		return "", fmt.Errorf("the page shows no join code: %.400s", body)
	}
	return html.UnescapeString(m[1]), nil
}

func fetch(ctx context.Context, c *http.Client, method, u string, form url.Values) (string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // read below
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s %s: %s: %.400s", method, resp.Request.URL, resp.Status, b)
	}
	return string(b), nil
}

// startNode joins the node with code and starts its agent, which reports
// the node's room every two seconds; the returned function stops it.
func startNode(ctx context.Context, o options, code string) (func(), error) {
	join := exec.CommandContext(ctx, o.binary, "node", "join", "--broker", o.machines, "--code", code, //nolint:gosec // the test's own binary
		"--dir", o.nodeDir, "--broker-ca", o.caFile)
	if out, err := join.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("node join: %w: %s", err, out)
	}
	agentCtx, stop := context.WithCancel(ctx)
	node := exec.CommandContext(agentCtx, o.binary, "node", "--broker", o.machines, "--dir", o.nodeDir, //nolint:gosec // the test's own binary
		"--broker-ca", o.caFile, "--every", "2s")
	node.Stdout, node.Stderr = os.Stdout, os.Stderr
	if err := node.Start(); err != nil {
		stop()
		return nil, fmt.Errorf("start the node agent: %w", err)
	}
	return func() { stop(); _ = node.Wait() }, nil
}

// logs reads the customer's log and the leader's row, as the app role,
// which sees one customer's events once it names them.
type logs struct {
	conn     *pgx.Conn
	customer string
}

func openLog(ctx context.Context, o options) (*logs, error) {
	conn, err := pgx.Connect(ctx, o.postgresDSN)
	if err != nil {
		return nil, fmt.Errorf("connect to Postgres: %w", err)
	}
	return &logs{conn: conn, customer: o.customer}, nil
}

func (l *logs) close(ctx context.Context) { _ = l.conn.Close(context.WithoutCancel(ctx)) }

// events returns the customer's whole log, in order.
func (l *logs) events(ctx context.Context) ([]eventlog.Event, error) {
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read only
	if _, err := tx.Exec(ctx, "SELECT set_config('dispatchyard.customer', $1, true)", l.customer); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT body FROM dispatchyard.events ORDER BY seq")
	if err != nil {
		return nil, err
	}
	var out []eventlog.Event
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		e, err := eventlog.UnmarshalCanonical(body)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (l *logs) waitFor(ctx context.Context, match func(eventlog.Event) bool) error {
	for {
		events, err := l.events(ctx)
		if err != nil {
			return err
		}
		for _, e := range events {
			if match(e) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// leader is the leader's row: the broker holding the lease, and its term.
type leader struct {
	holder string
	term   int64
}

func (l *logs) leader(ctx context.Context) (leader, error) {
	var ld leader
	err := l.conn.QueryRow(ctx, "SELECT holder, term FROM dispatchyard.leader WHERE expires_at > now()").
		Scan(&ld.holder, &ld.term)
	return ld, err
}

// pod is the pod a leader's holder runs in: a broker names itself by its
// host name, the pod's, a dash and ten random characters.
func (ld leader) pod() string {
	if i := strings.LastIndex(ld.holder, "-"); i > 0 {
		return ld.holder[:i]
	}
	return ld.holder
}

// leases is what the log says of the agent's leases: which were granted and
// which released, in log order.
func leases(events []eventlog.Event, ids map[string]bool) (granted, released map[string]int) {
	granted, released = make(map[string]int), make(map[string]int)
	for _, e := range events {
		if !ids[e.Subject] {
			continue
		}
		switch e.Type {
		case lease.TypeGranted:
			granted[e.Subject]++
		case lease.TypeReleased:
			released[e.Subject]++
		}
	}
	return granted, released
}

// drill releases each lease once the log shows it granted, and removes the
// leading broker's pod after o.releasesBefore releases, until every lease
// was granted and released. It returns the leader removed and when.
func drill(ctx context.Context, o options, c *dispatchyard.Client, l *logs, ids map[string]bool) (removedLeader, error) {
	var removed removedLeader
	releases := 0
	for {
		events, err := l.events(ctx)
		if err != nil {
			return removed, err
		}
		granted, released := leases(events, ids)
		if removed.pod != "" && removed.taken == 0 {
			if ld, err := l.leader(ctx); err == nil && ld.holder != removed.was.holder {
				removed.taken = len(events)
				log.Printf("%s took over, term %d, with %d events in the log", ld.holder, ld.term, removed.taken)
			}
		}
		if len(released) == len(ids) {
			return removed, nil
		}
		for id := range ids {
			if granted[id] == 0 || released[id] > 0 {
				continue
			}
			if _, err := c.Release(ctx, dispatchyard.ReleaseInput{LeaseID: id}); err != nil {
				// A dropped connection may or may not have released it: the
				// log says, on the next pass.
				log.Printf("release %s: %v", id, err)
				continue
			}
			releases++
			log.Printf("released %s (%d of %d)", id, releases, len(ids))
			if releases == o.releasesBefore && removed.pod == "" {
				if removed, err = removeLeader(ctx, o, l); err != nil {
					return removed, err
				}
			}
		}
		select {
		case <-ctx.Done():
			return removed, fmt.Errorf("%d of %d leases released when the time ran out: %w",
				len(released), len(ids), ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}

type removedLeader struct {
	pod string
	was leader
	// taken is how many events the log held when another broker was seen
	// leading: every grant after them is the new leader's, since the
	// removed one's writes fail on its old term.
	taken int
}

func removeLeader(ctx context.Context, o options, l *logs) (removedLeader, error) {
	ld, err := l.leader(ctx)
	if err != nil {
		return removedLeader{}, fmt.Errorf("read the leader: %w", err)
	}
	pod := ld.pod()
	log.Printf("removing the leader %s (term %d), pod %s, with no grace period", ld.holder, ld.term, pod)
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", o.kubeconfig, "-n", o.namespace, //nolint:gosec // the test's own values
		"delete", "pod", pod, "--grace-period=0", "--force", "--wait=false")
	if out, err := cmd.CombinedOutput(); err != nil {
		return removedLeader{}, fmt.Errorf("delete the leader's pod: %w: %s", err, out)
	}
	return removedLeader{pod: pod, was: ld}, nil
}

// check reads the whole log once the drill is over.
func check(ctx context.Context, o options, l *logs, ids map[string]bool, removed removedLeader) error {
	if removed.pod == "" {
		return errors.New("the leader was never removed")
	}
	events, err := l.events(ctx)
	if err != nil {
		return err
	}
	var problems []string
	granted, released := leases(events, ids)
	for id := range ids {
		if granted[id] != 1 {
			problems = append(problems, fmt.Sprintf("lease %s was granted %d times", id, granted[id]))
		}
		if released[id] != 1 {
			problems = append(problems, fmt.Sprintf("lease %s was released %d times", id, released[id]))
		}
	}
	holding, most, after := 0, 0, 0
	for i, e := range events {
		if !ids[e.Subject] {
			continue
		}
		switch e.Type {
		case lease.TypeGranted:
			holding++
			most = max(most, holding)
			if removed.taken > 0 && i >= removed.taken {
				after++
			}
		case lease.TypeReleased:
			holding--
		}
	}
	log.Printf("%d leases, each granted and released once: %t; at most %d held room at once; %d granted by the new leader",
		len(ids), len(problems) == 0, most, after)
	if most > o.perCustomer {
		problems = append(problems, fmt.Sprintf("%d leases held room at once, over the policy's %d", most, o.perCustomer))
	}
	if after == 0 {
		problems = append(problems, "no lease was granted once another broker led")
	}
	now, err := l.leader(ctx)
	if err != nil {
		return fmt.Errorf("read the new leader: %w", err)
	}
	log.Printf("leader before: %s, term %d; now: %s, term %d", removed.was.holder, removed.was.term, now.holder, now.term)
	if now.holder == removed.was.holder || now.term <= removed.was.term {
		problems = append(problems, "the leader did not change, or its term did not go up")
	}
	if now.pod() == removed.pod {
		problems = append(problems, "the new leader runs in the removed pod")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}
