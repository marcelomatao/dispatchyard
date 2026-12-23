//go:build e2e

package e2e

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestE2ESignInWithDex signs a person in to a cluster-mode broker through
// Dex, as a browser would, and checks they come back signed in to the
// board, which refuses them since Dex gives them no group and so no role;
// then that a replayed callback is refused, that the session cookie has the
// right attributes, and that signing out ends the session on the server.
func TestE2ESignInWithDex(t *testing.T) {
	c := startSignInCluster(t)

	b := c.browser(t)
	code, board, cb := b.signIn(t)
	if code != http.StatusForbidden || !strings.Contains(board, "signed in as ada@example.test") ||
		!strings.Contains(board, "no role") {
		t.Fatalf("the board = %d, want 403 naming the person, who has no role:\n%s", code, board)
	}

	set := b.setCookie("__Host-dispatchyard_session")
	for _, attr := range []string{"; Path=/", "; HttpOnly", "; Secure", "; SameSite=Lax"} {
		if !strings.Contains(set, attr) {
			t.Errorf("the session cookie %q lacks %s", set, attr)
		}
	}
	if strings.Contains(strings.ToLower(set), "domain=") {
		t.Errorf("the session cookie %q has a Domain", set)
	}

	// The callback again, with the login cookie it had: refused, and no new
	// session.
	replay := c.browser(t)
	replay.addCookie(t, "__Host-dispatchyard_login", cb.loginCookie)
	if code, _ := replay.get(t, cb.url); code != http.StatusBadRequest {
		t.Errorf("replayed callback = %d, want 400", code)
	}
	if replay.setCookie("__Host-dispatchyard_session") != "" {
		t.Error("the replayed callback set a session cookie")
	}

	// A sign-out without the session's form token, as another site's page
	// could post, ends nothing.
	if code, _ := b.post(t, "/auth/logout"); code != http.StatusForbidden {
		t.Errorf("POST /auth/logout without the form token = %d, want 403", code)
	}
	if code, _ := b.getNoFollow(t, "/board"); code != http.StatusForbidden {
		t.Errorf("GET /board after a refused sign-out = %d, want 403: still signed in, with no role", code)
	}

	// Signing out from the board's form ends the session on the server:
	// the old cookie, sent again by hand, no longer opens the board.
	sessionValue := b.cookieValue(t, "__Host-dispatchyard_session")
	token := formToken(t, board)
	if code, body := b.postForm(t, "/auth/logout", url.Values{"token": {token}}); code != http.StatusOK ||
		!strings.Contains(body, "signed out") {
		t.Errorf("POST /auth/logout = %d:\n%s", code, body)
	}
	if code, _ := b.getNoFollow(t, "/board"); code != http.StatusSeeOther {
		t.Errorf("GET /board after sign-out = %d, want 303 to sign in", code)
	}
	stale := c.browser(t)
	stale.addCookie(t, "__Host-dispatchyard_session", sessionValue)
	if code, _ := stale.getNoFollow(t, "/board"); code != http.StatusSeeOther {
		t.Errorf("GET /board with the signed-out session = %d, want 303 to sign in", code)
	}
}

// TestE2ESignInRefusesATamperedState checks that a callback whose state was
// changed on the way signs no one in.
func TestE2ESignInRefusesATamperedState(t *testing.T) {
	c := startSignInCluster(t)
	b := c.browser(t)
	b.stopAtCallback = true
	b.signIn(t)
	cb, err := url.Parse(b.callback)
	if err != nil || cb.Path != "/auth/callback" {
		t.Fatalf("the sign-in did not reach the callback: %q", b.callback)
	}
	q := cb.Query()
	q.Set("state", q.Get("state")+"tampered")
	cb.RawQuery = q.Encode()
	b.stopAtCallback = false
	if code, body := b.get(t, cb.String()); code != http.StatusBadRequest {
		t.Errorf("callback with a tampered state = %d, want 400:\n%s", code, body)
	}
	if code, _ := b.getNoFollow(t, "/board"); code != http.StatusSeeOther {
		t.Errorf("GET /board after a tampered callback = %d, want 303 to sign in", code)
	}
}

// TestE2ESignInWithDexGroups signs a person in through Dex's test
// connector, which puts them in the group "authors". With the groups scope
// set, Dex sends that group and the roles file makes authors viewers, so
// the board opens for them.
func TestE2ESignInWithDexGroups(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir)
	broker := holdAddr(t)
	d := startDexWith(t, dir, ca, freeAddr(t), broker.addr(), map[string]string{"MockCallback": "yes"})
	c := &signInCluster{ca: ca, base: startClusterBrokerWith(t, dir, ca, broker, d.issuer, brokerOptions{
		settings: map[string]string{"oidc_groups_scope": "groups"},
		roles:    `{"groups": [{"group": "authors", "roles": ["viewer"]}]}`,
	})}

	b := c.browser(t)
	code, board := b.get(t, c.base+"/board")
	if code != http.StatusOK || !strings.Contains(board, "signed in as kilgore@kilgore.trout") {
		t.Fatalf("the board = %d, want 200 for kilgore@kilgore.trout, a viewer:\n%s", code, board)
	}
}

// signInCluster is Dex and a cluster-mode broker that signs people in
// through it, with the CA both trust.
type signInCluster struct {
	base string
	ca   *testCA
}

func startSignInCluster(t *testing.T) *signInCluster {
	t.Helper()
	dir := t.TempDir()
	ca := newTestCA(t, dir)
	broker := holdAddr(t)
	d := startDex(t, dir, ca, freeAddr(t), broker.addr())
	return &signInCluster{base: startClusterBroker(t, dir, ca, broker, d.issuer), ca: ca}
}

// startClusterBroker starts `dispatchyard server --config` in cluster mode
// behind the held address at, signing in through issuer, and stops it with
// SIGTERM when the test ends. The broker binds a port of its own, which at
// passes connections on to; its public URL and MCP resource name at's
// address. The broker trusts the test CA through SSL_CERT_FILE.
func startClusterBroker(t *testing.T, dir string, ca *testCA, at *cutProxy, issuer string) string {
	t.Helper()
	return startClusterBrokerWith(t, dir, ca, at, issuer, brokerOptions{})
}

// brokerOptions change what startClusterBrokerWith starts.
type brokerOptions struct {
	// settings are more settings, or other values for the usual ones.
	settings map[string]string
	// roles is the roles file's content; empty makes the group dy-viewers
	// viewers.
	roles string
	// agentIssuer issues the registered agent's tokens; empty means the
	// sign-in provider does.
	agentIssuer string
}

// startClusterBrokerWith is startClusterBroker with opts.
func startClusterBrokerWith(t *testing.T, dir string, ca *testCA, at *cutProxy, issuer string,
	opts brokerOptions) string {
	t.Helper()
	addr := at.addr()
	certFile, keyFile := ca.issue(t, dir, "broker")
	secretFile := filepath.Join(dir, "client-secret")
	if err := os.WriteFile(secretFile, []byte(dexClientSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Cluster mode needs a roles file. Dex's password database sends no
	// groups claim, so no one who signs in here is in this group.
	rolesFile := filepath.Join(dir, "roles.json")
	roles := opts.roles
	if roles == "" {
		roles = `{"groups": [{"group": "dy-viewers", "roles": ["viewer"]}]}`
	}
	if err := os.WriteFile(rolesFile, []byte(roles), 0o600); err != nil {
		t.Fatal(err)
	}
	// One registered agent of customer acme, whose tokens Dex would issue,
	// or opts.agentIssuer; cluster mode does not start without one.
	agentsFile := filepath.Join(dir, "agents.json")
	agents := `{"agents": [{"name": "build-bot", "issuer": "` + cmp.Or(opts.agentIssuer, issuer) +
		`", "client_id": "build-bot", "owner": "ops", "customer": "acme"}]}`
	if err := os.WriteFile(agentsFile, []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}
	// The broker keeps its log in a schema of its own, which migrate set
	// up, seals blockers with a master key the operator made, and signs
	// answers with a key the operator made in the same form, 32 raw bytes.
	appDSN, schema := clusterLog(t)
	writeMasterKey(t, filepath.Join(dir, "master.key"))
	writeMasterKey(t, filepath.Join(dir, "answer.key"))
	// It signs checkpoints of the log with a key the operator made with
	// the binary, which a broker never makes.
	if out, err := exec.CommandContext(t.Context(), binary, "keys", "checkpoint",
		"--out", filepath.Join(dir, "checkpoint.key")).CombinedOutput(); err != nil {
		t.Fatalf("keys checkpoint: %v\n%s", err, out)
	}
	values := map[string]string{
		"mode":                    "cluster",
		"postgres_dsn":            appDSN,
		"listen":                  "127.0.0.1:0",
		"tls_cert_file":           certFile,
		"tls_key_file":            keyFile,
		"oidc_issuer":             issuer,
		"oidc_client_id":          dexClientID,
		"oidc_client_secret_file": secretFile,
		"public_url":              "https://" + addr,
		"roles_file":              rolesFile,
		"mcp_resource":            "https://" + addr + "/mcp",
		"agent_auth_servers":      cmp.Or(opts.agentIssuer, issuer),
		"agents_file":             agentsFile,
		"postgres_schema":         schema,
		"master_key_file":         filepath.Join(dir, "master.key"),
		"answer_key_file":         filepath.Join(dir, "answer.key"),
		"keys_dir":                filepath.Join(dir, "keys"),
		"checkpoint_key_file":     filepath.Join(dir, "checkpoint.key"),
		"checkpoint_dir":          filepath.Join(dir, "checkpoints"),
	}
	maps.Copy(values, opts.settings)
	settings, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	settingsFile := filepath.Join(dir, "dispatchyard.json")
	if err := os.WriteFile(settingsFile, settings, 0o600); err != nil {
		t.Fatal(err)
	}

	// t.Context ends before the cleanup runs, which stops the broker with
	// SIGTERM to check that it stops cleanly; so the broker gets its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
	cmd := exec.CommandContext(ctx, binary, "server", "--config", settingsFile)
	cmd.Env = brokerEnv(ca.pemFile)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	listening := make(chan string, 1)
	var logged syncBuffer
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			_, _ = logged.Write([]byte(scan.Text() + "\n"))
			var line struct {
				Msg       string `json:"msg"`
				HTTPSAddr string `json:"https_addr"`
			}
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line.HTTPSAddr
			}
		}
	}()
	t.Cleanup(func() {
		defer cancel()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		<-logDone
		if err := cmd.Wait(); err != nil {
			t.Errorf("the broker exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
		}
		for _, secret := range []string{dexClientSecret, "id_token", "access_token"} {
			if strings.Contains(logged.String(), secret) {
				t.Errorf("the broker's log holds %q:\n%s", secret, logged.String())
			}
		}
	})
	select {
	case got := <-listening:
		host, _, err := net.SplitHostPort(got)
		if err != nil || host != "127.0.0.1" {
			t.Fatalf("the broker listens on %s, want 127.0.0.1", got)
		}
		at.forwardTo(got)
	case <-logDone:
		t.Fatalf("the broker exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatalf("the broker did not start listening in time:\n%s", logged.String())
	}
	return "https://" + addr
}

// brokerEnv is the test's environment without settings or trust roots of
// its own, plus SSL_CERT_FILE naming the test CA.
func brokerEnv(caFile string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "DISPATCHYARD_") || name == "SSL_CERT_FILE" || name == "SSL_CERT_DIR" {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "SSL_CERT_FILE="+caFile)
}

// browser is an HTTP client with a cookie jar that follows redirects, as a
// browser does, and records what it was sent along the way.
type browser struct {
	base   string
	client *http.Client
	jar    *cookiejar.Jar
	// last is the URL of the page the last request ended on.
	last *url.URL
	// setCookies are the Set-Cookie headers it received, in order.
	setCookies []string
	// callback is the broker callback it was sent to, and loginCookie the
	// login cookie it had then.
	callback    string
	loginCookie string
	// stopAtCallback stops following redirects at the broker's callback,
	// and noFollow stops at the first redirect.
	stopAtCallback bool
	noFollow       bool
}

// callbackVisit is a callback a sign-in went through.
type callbackVisit struct {
	url, loginCookie string
}

func (c *signInCluster) browser(t *testing.T) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{base: c.base, jar: jar}
	b.client = &http.Client{
		Jar:           jar,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: c.ca.pool, MinVersion: tls.VersionTLS12}},
		CheckRedirect: b.checkRedirect,
	}
	t.Cleanup(b.client.CloseIdleConnections)
	return b
}

func (b *browser) checkRedirect(req *http.Request, _ []*http.Request) error {
	if req.Response != nil {
		b.setCookies = append(b.setCookies, req.Response.Header.Values("Set-Cookie")...)
	}
	if b.noFollow {
		return http.ErrUseLastResponse
	}
	if req.URL.Path == "/auth/callback" && strings.HasPrefix(req.URL.String(), b.base) {
		b.callback = req.URL.String()
		for _, ck := range b.jar.Cookies(req.URL) {
			if ck.Name == "__Host-dispatchyard_login" {
				b.loginCookie = ck.Value
			}
		}
		if b.stopAtCallback {
			return http.ErrUseLastResponse
		}
	}
	return nil
}

// signIn opens the board, follows it to Dex's password form, signs in as
// ada@example.test with the password "test", and follows the redirects
// back. It returns the last status and page and the callback it went
// through.
func (b *browser) signIn(t *testing.T) (int, string, callbackVisit) {
	t.Helper()
	code, form := b.get(t, b.base+"/board")
	if code != http.StatusOK || !strings.Contains(form, `name="password"`) {
		t.Fatalf("GET /board did not lead to Dex's password form: %d\n%s", code, form)
	}
	action := regexp.MustCompile(`<form method="post" action="([^"]+)"`).FindStringSubmatch(form)
	if action == nil {
		t.Fatalf("no form on Dex's page:\n%s", form)
	}
	post, err := url.Parse(html.UnescapeString(action[1]))
	if err != nil {
		t.Fatal(err)
	}
	code, page := b.send(t, http.MethodPost, b.last.ResolveReference(post).String(),
		url.Values{"login": {"ada@example.test"}, "password": {"test"}})
	// The board answers 403 to a person with no role, as everyone who
	// signs in through Dex's password database is.
	if !b.stopAtCallback && code != http.StatusOK && code != http.StatusForbidden {
		t.Fatalf("signing in at Dex ended with %d:\n%s", code, page)
	}
	return code, page, callbackVisit{url: b.callback, loginCookie: b.loginCookie}
}

func (b *browser) get(t *testing.T, rawURL string) (int, string) {
	t.Helper()
	return b.send(t, http.MethodGet, rawURL, nil)
}

// post POSTs an empty form to path on the broker.
func (b *browser) post(t *testing.T, path string) (int, string) {
	t.Helper()
	return b.send(t, http.MethodPost, b.base+path, url.Values{})
}

// postForm POSTs form to path on the broker.
func (b *browser) postForm(t *testing.T, path string, form url.Values) (int, string) {
	t.Helper()
	return b.send(t, http.MethodPost, b.base+path, form)
}

// formTokenPattern finds the form token a page's forms post.
var formTokenPattern = regexp.MustCompile(`<input type="hidden" name="token" value="([^"]+)">`)

// formToken returns the form token the forms of page post, or fails.
func formToken(t *testing.T, page string) string {
	t.Helper()
	m := formTokenPattern.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the page has no form token:\n%s", page)
	}
	return m[1]
}

// getNoFollow GETs path on the broker without following a redirect.
func (b *browser) getNoFollow(t *testing.T, path string) (int, string) {
	t.Helper()
	b.noFollow = true
	defer func() { b.noFollow = false }()
	return b.send(t, http.MethodGet, b.base+path, nil)
}

// send sends a request, with form as its body when it is not nil, and
// returns the final status and body.
func (b *browser) send(t *testing.T, method, rawURL string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	b.setCookies = append(b.setCookies, resp.Header.Values("Set-Cookie")...)
	b.last = resp.Request.URL
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(page)
}

// setCookie returns the last Set-Cookie header the browser received for
// the cookie called name, or "".
func (b *browser) setCookie(name string) string {
	for i := len(b.setCookies) - 1; i >= 0; i-- {
		if strings.HasPrefix(b.setCookies[i], name+"=") {
			return b.setCookies[i]
		}
	}
	return ""
}

// cookieValue returns the value of the broker cookie called name in the
// jar, or fails.
func (b *browser) cookieValue(t *testing.T, name string) string {
	t.Helper()
	u, err := url.Parse(b.base)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range b.jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	t.Fatalf("the browser has no %s cookie", name)
	return ""
}

// addCookie puts a broker cookie in the jar by hand.
func (b *browser) addCookie(t *testing.T, name, value string) {
	t.Helper()
	u, err := url.Parse(b.base)
	if err != nil {
		t.Fatal(err)
	}
	b.jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/", Secure: true}})
}
