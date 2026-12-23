//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestE2ELogin signs an operator in with `dispatchyard login` through Dex,
// following the address it prints as a browser would, and checks the
// token it keeps: in the config folder, for its owner only, naming them.
// Then `login --fresh` asks Dex to sign them in again with max_age=0.
func TestE2ELogin(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir)
	d := startDexWith(t, dir, ca, freeAddr(t), freeAddr(t), map[string]string{"PublicClient": "yes"})
	u := newCLIUser(t, ca)

	out, authURL := u.login(t, d.issuer, "opal@example.test", "--broker", "https://127.0.0.1:1")
	if !strings.HasPrefix(out, "Signed in as opal@example.test until ") {
		t.Errorf("login said %q, want it signed in as opal@example.test", out)
	}
	q := authURL.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("max_age") != "43200" || q.Get("nonce") == "" ||
		!strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Errorf("login sent the person to %s", authURL)
	}

	path := filepath.Join(u.home, "dispatchyard", "token.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the token file has mode %#o, want 0600", info.Mode().Perm())
	}
	first := u.token(t)
	if first.Issuer != d.issuer || first.ClientID != dexClientID || first.Broker != "https://127.0.0.1:1" ||
		first.Name != "opal@example.test" || strings.Count(first.IDToken, ".") != 2 {
		t.Errorf("the token file holds %+v", first)
	}
	if strings.Contains(out, first.IDToken) {
		t.Error("login printed the ID token")
	}

	_, authURL = u.login(t, d.issuer, "opal@example.test", "--fresh")
	if got := authURL.Query().Get("max_age"); got != "0" {
		t.Errorf("login --fresh asked for max_age=%q, want 0", got)
	}
	if again := u.token(t); again.IDToken == first.IDToken || again.AuthTime.Before(first.AuthTime) {
		t.Errorf("login --fresh kept %+v, want a new token signed in no earlier than %v", again, first.AuthTime)
	}
}

// cliUser runs the command line as a person would: with their own config
// folder, trusting the test CA, and with no settings from the test's
// environment.
type cliUser struct {
	ca   *testCA
	home string
	env  []string
}

func newCLIUser(t *testing.T, ca *testCA) *cliUser {
	t.Helper()
	home := t.TempDir()
	return &cliUser{ca: ca, home: home, env: append(brokerEnv(ca.pemFile), "XDG_CONFIG_HOME="+home)}
}

// cliToken is the token file, as far as the tests read it.
type cliToken struct {
	Issuer   string    `json:"issuer"`
	ClientID string    `json:"client_id"`
	Broker   string    `json:"broker"`
	IDToken  string    `json:"id_token"`
	Name     string    `json:"name"`
	AuthTime time.Time `json:"auth_time"`
}

func (u *cliUser) token(t *testing.T) cliToken {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(u.home, "dispatchyard", "token.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tok cliToken
	if err := json.Unmarshal(data, &tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

// login runs `dispatchyard login` at issuer with args, signs in at Dex as
// email with the password "test" at the address it prints, and returns
// what it printed on stdout and that address.
func (u *cliUser) login(t *testing.T, issuer, email string, args ...string) (string, *url.URL) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append([]string{
		"login", "--issuer", issuer, "--client-id", dexClientID, "--scope", "groups",
	}, args...)...)
	cmd.Env = u.env
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	shown := make(chan string, 1)
	var logged syncBuffer
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			_, _ = logged.Write([]byte(scan.Text() + "\n"))
			if line := strings.TrimSpace(scan.Text()); strings.HasPrefix(line, "https://") {
				shown <- line
			}
		}
	}()
	var authURL *url.URL
	select {
	case raw := <-shown:
		if authURL, err = url.Parse(raw); err != nil {
			t.Fatal(err)
		}
	case <-logDone:
		_ = cmd.Wait()
		t.Fatalf("login printed no address to sign in at:\n%s", logged.String())
	}
	if page := u.signInAtDex(ctx, t, authURL.String(), email); !strings.Contains(page, "Signed in") {
		t.Errorf("the browser ended on %q, want the command line's page saying they are signed in", page)
	}
	<-logDone
	if err := cmd.Wait(); err != nil {
		t.Fatalf("login: %v\n%s", err, logged.String())
	}
	return stdout.String(), authURL
}

// signInAtDex opens authURL in a new browser that trusts the test CA,
// signs in at Dex's password form as email with the password "test",
// follows the redirects back and returns the last page.
func (u *cliUser) signInAtDex(ctx context.Context, t *testing.T, authURL, email string) string {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Jar:       jar,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: u.ca.pool, MinVersion: tls.VersionTLS12}},
	}
	defer client.CloseIdleConnections()
	do := func(method, target string, form url.Values) (*url.URL, string) {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, target, body)
		if err != nil {
			t.Fatal(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		defer resp.Body.Close()
		page, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.Request.URL, string(page)
	}
	at, form := do(http.MethodGet, authURL, nil)
	action := regexp.MustCompile(`<form method="post" action="([^"]+)"`).FindStringSubmatch(form)
	if action == nil {
		t.Fatalf("no password form at Dex:\n%s", form)
	}
	post, err := url.Parse(html.UnescapeString(action[1]))
	if err != nil {
		t.Fatal(err)
	}
	_, page := do(http.MethodPost, at.ResolveReference(post).String(),
		url.Values{"login": {email}, "password": {"test"}})
	return page
}

// TestE2ECLIOverHTTPS signs an admin and an operator in to a cluster-mode
// broker with `dispatchyard login` through Dex, and has each call the
// admin API over https with their ID token: the admin creates and lists
// customers, the operator lists blockers and agents and may not create a
// customer.
func TestE2ECLIOverHTTPS(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir)
	held := holdAddr(t)
	brokerAddr := held.addr()
	d := startDexWith(t, dir, ca, freeAddr(t), brokerAddr, map[string]string{"PublicClient": "yes"})
	broker := startClusterBrokerWith(t, dir, ca, held, d.issuer, brokerOptions{
		settings: map[string]string{"oidc_groups_scope": "groups"},
		roles: `{"groups": [{"group": "dy-operators", "roles": ["operator"], "max_level": "D"},
			{"group": "dy-admins", "roles": ["admin"]}]}`,
	})

	admin := newCLIUser(t, ca)
	admin.login(t, d.issuer, "adam@example.test", "--broker", broker)
	if code, out, errOut := dy(t, admin.env, "customers", "create", "globex"); code != 0 || out != "Created customer globex.\n" {
		t.Fatalf("customers create as the admin: exit %d, %q, %s", code, out, errOut)
	}
	code, out, errOut := dy(t, admin.env, "customers", "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || !strings.HasPrefix(lines[1], "acme ") || !strings.Contains(lines[1], "settings") ||
		!strings.HasPrefix(lines[2], "globex ") || !strings.HasSuffix(lines[2], "adam@example.test") {
		t.Errorf("customers list as the admin: exit %d\n%s%s", code, out, errOut)
	}

	operator := newCLIUser(t, ca)
	operator.login(t, d.issuer, "opal@example.test", "--broker", broker)
	for _, args := range [][]string{
		{"blockers", "list", "--customer", "acme"},
		{"blockers", "list", "--customer", "globex", "--state", "all"},
		{"agents", "list", "--customer", "acme"},
	} {
		code, out, errOut := dy(t, operator.env, args...)
		if code != 0 || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 {
			t.Errorf("%v as the operator: exit %d\n%s%s; want an empty table", args, code, out, errOut)
		}
	}
	if code, _, errOut := dy(t, operator.env, "customers", "create", "initech"); code != 1 ||
		!strings.Contains(errOut, "the broker refused") {
		t.Errorf("customers create as the operator: exit %d, %q; want a refusal", code, errOut)
	}
	if code, _, errOut := dy(t, operator.env, "blockers", "list"); code != 2 || !strings.Contains(errOut, "--customer") {
		t.Errorf("blockers list over https with no customer: exit %d, %q; want a usage error", code, errOut)
	}

	// With no sign-in kept, the command line says to sign in.
	nobody := newCLIUser(t, ca)
	if code, _, errOut := dy(t, nobody.env, "agents", "list", "--broker", broker, "--customer", "acme"); code != 1 ||
		!strings.Contains(errOut, "dispatchyard login") {
		t.Errorf("agents list with no sign-in: exit %d, %q", code, errOut)
	}
}
