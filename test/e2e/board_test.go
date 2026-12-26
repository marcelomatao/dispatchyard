//go:build e2e

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

// chromeBinEnv names a Chrome or Chromium binary for the board's browser
// tests, instead of the first one chromedp finds on the PATH.
const chromeBinEnv = "DISPATCHYARD_TEST_CHROME_BIN"

// TestE2EBoardInABrowser drives the board in headless Chrome as an
// operator would. An agent of customer acme raises two blockers over MCP;
// the operator, who signs in through Dex as a member of "authors", made
// operators up to level D, finds them listed level D first, reads the D
// one with its evidence as plain text, answers it, and finds the answer
// on the blocker. Then they put in a rule, which answers the next blocker of
// its kind, and write the judgment agent's notes, and find the agent on the
// agents page and all of it on the timeline. No page script fails and the policy refuses nothing.
func TestE2EBoardInABrowser(t *testing.T) {
	ctx := startChrome(t)
	messages := consoleOf(ctx, t)

	dir := t.TempDir()
	ca := newTestCA(t, dir)
	as := startAgentAS(t, dir, ca)
	broker := holdAddr(t)
	brokerAddr := broker.addr()
	d := startDexWith(t, dir, ca, freeAddr(t), brokerAddr, map[string]string{"MockCallback": "yes"})
	base := startClusterBrokerWith(t, dir, ca, broker, d.issuer, brokerOptions{
		settings:    map[string]string{"oidc_groups_scope": "groups"},
		roles:       `{"groups": [{"group": "authors", "roles": ["operator"], "max_level": "D"}]}`,
		agentIssuer: as.url,
	})

	now := time.Now().UTC()
	ids := as.raise(t, ca, base+"/mcp",
		map[string]any{
			"question": "Rename the dashboard?", "options": []string{"yes", "no"},
			"holds_up": "the dashboard", "level": "A",
			"deadline": now.Add(time.Hour).Format(time.RFC3339),
		},
		map[string]any{
			"question": "Ship <b>1.2</b> to production?", "options": []string{"ship it", "hold"},
			"holds_up": "the release", "level": "D",
			"deadline": now.Add(2 * time.Hour).Format(time.RFC3339),
			"evidence": []map[string]any{{
				"seen_at": now.Format(time.RFC3339),
				"text":    `CI passed <img src=x onerror="document.title='owned'">`,
				"source":  "https://ci.example.test/run/42",
			}},
		})
	low, high := ids[0], ids[1]

	// Signing in: Dex's test connector sends the browser straight back.
	do(ctx, t, chromedp.Navigate(base+"/board"), chromedp.WaitVisible(chromedp.ID("customer")))
	if who := read(ctx, t, chromedp.Text(chromedp.CSS(".who"))); !strings.Contains(who, "kilgore@kilgore.trout") {
		t.Errorf("the board says %q, want it signed in as kilgore@kilgore.trout", who)
	}

	// The list: level D first, though A's deadline is sooner.
	do(ctx, t, chromedp.SetValue(chromedp.ID("customer"), "acme"),
		chromedp.Click(chromedp.CSS("form.choose button")),
		chromedp.WaitVisible(chromedp.CSS("table.blockers")))
	var rows []string
	for _, n := range read(ctx, t, chromedp.Nodes(chromedp.CSSAll("table.blockers tbody tr"))) {
		rows = append(rows, n.AttributeValue("id"))
	}
	if want := []string{"blocker-" + high, "blocker-" + low}; !slices.Equal(rows, want) {
		t.Errorf("the list's rows = %v, want %v", rows, want)
	}

	// The D blocker: its text and evidence as plain text, and no link.
	do(ctx, t, chromedp.Click(chromedp.CSS("#blocker-"+high+" a")), chromedp.WaitVisible(chromedp.ID("question")))
	if q := read(ctx, t, chromedp.Text(chromedp.ID("question"))); q != "Ship <b>1.2</b> to production?" {
		t.Errorf("the question reads %q, want the agent's text as it is", q)
	}
	ev := read(ctx, t, chromedp.Text(chromedp.ID("evidence")))
	for _, want := range []string{`<img src=x onerror="document.title='owned'">`, "https://ci.example.test/run/42"} {
		if !strings.Contains(ev, want) {
			t.Errorf("the evidence reads %q, want it to show %q as text", ev, want)
		}
	}
	for _, sel := range []string{"#question *", "#evidence a", "#evidence img"} {
		if n := read(ctx, t, chromedp.Nodes(chromedp.CSSAll(sel), chromedp.AtLeast(0))); len(n) != 0 {
			t.Errorf("the page has %d elements %q, want none: the agent's text made markup", len(n), sel)
		}
	}
	if title := read(ctx, t, chromedp.Title()); strings.Contains(title, "owned") {
		t.Errorf("the page's title is %q: the agent's text ran", title)
	}
	// board.js ran under the policy: it moved the broker's UTC text of
	// each time to its title.
	if a := read(ctx, t, chromedp.AttributeValue(chromedp.CSS("#deadline time"), "title")); !a.Exists ||
		!strings.HasSuffix(a.Value, " UTC") {
		t.Errorf("the deadline's title = %+v, want the broker's UTC text, set by board.js", a)
	}

	// The answer, from a sign-in a moment old.
	do(ctx, t, chromedp.Click(chromedp.ID("answer-link")), chromedp.WaitVisible(chromedp.CSS("form.once")),
		chromedp.Click(chromedp.ID("option-0")),
		chromedp.SendKeys(chromedp.ID("reason"), "the canary is green"),
		chromedp.Click(chromedp.CSS("form.once button[type=submit]")),
		chromedp.WaitVisible(chromedp.ID("answer")))
	answer := read(ctx, t, chromedp.Text(chromedp.ID("answer")))
	for _, want := range []string{"ship it", "the canary is green", "kilgore@kilgore.trout"} {
		if !strings.Contains(answer, want) {
			t.Errorf("the answer reads %q, want it to hold %q", answer, want)
		}
	}
	if s := read(ctx, t, chromedp.Text(chromedp.ID("state"))); s != "answered" {
		t.Errorf("the blocker's state = %q, want answered", s)
	}
	if n := read(ctx, t, chromedp.Nodes(chromedp.CSSAll("#answer-link"), chromedp.AtLeast(0))); len(n) != 0 {
		t.Error("an answered blocker still offers its answer form")
	}

	// A rule: put in as a file, confirmed with one press, and then a
	// blocker it covers has its answer at once.
	do(ctx, t, chromedp.Click(chromedp.CSS(`header a[href^="/board/rules"]`)),
		chromedp.WaitVisible(chromedp.ID("add-rules")),
		chromedp.SetValue(chromedp.ID("file"), `{"rules": [{"kind": "rename-dashboard", "repo": "acme/app",
			"options": ["yes", "no"], "answer": "no", "reason": "links to it would break"}]}`),
		chromedp.Click(chromedp.CSS("#add-rules button")),
		chromedp.WaitVisible(chromedp.CSS("#rules-waiting section.rule")),
		chromedp.Click(chromedp.CSS("#rules-waiting section.rule form button")),
		chromedp.WaitVisible(chromedp.CSS("#rules-in-force section.rule")))
	ruled := as.raise(t, ca, base+"/mcp", map[string]any{
		"question": "Rename this dashboard too?", "options": []string{"yes", "no"},
		"holds_up": "the dashboard", "level": "A", "kind": "rename-dashboard", "repo": "acme/app",
		"evidence": []map[string]any{{"seen_at": time.Now().UTC().Format(time.RFC3339), "text": "it has no title"}},
	})[0]
	do(ctx, t, chromedp.Navigate(base+"/board/blockers/"+ruled+"?customer=acme"), chromedp.WaitVisible(chromedp.ID("answer")))
	if a := read(ctx, t, chromedp.Text(chromedp.ID("answer"))); !strings.Contains(a, "links to it would break") {
		t.Errorf("the rule's answer reads %q, want its reason", a)
	}

	// The notes for the judgment agent, kept as they were written.
	do(ctx, t, chromedp.Click(chromedp.CSS(`header a[href^="/board/notes"]`)),
		chromedp.WaitVisible(chromedp.CSS("textarea#notes")),
		chromedp.SetValue(chromedp.ID("notes"), "Prefer what is easy to undo."),
		chromedp.Click(chromedp.CSS("form.once button")),
		chromedp.WaitVisible(chromedp.ID("notes-by")))
	if by := read(ctx, t, chromedp.Text(chromedp.ID("notes-by"))); !strings.Contains(by, "Version 1, by kilgore@kilgore.trout") {
		t.Errorf("the notes say %q, want who wrote them", by)
	}

	// The agents page and the timeline, newest first.
	do(ctx, t, chromedp.Click(chromedp.CSS(`header a[href^="/board/agents"]`)),
		chromedp.WaitVisible(chromedp.ID("agents")))
	if a := read(ctx, t, chromedp.Text(chromedp.ID("agent-build-bot"))); !strings.Contains(a, "ops") {
		t.Errorf("the agents page has build-bot as %q, want its owner ops", a)
	}
	do(ctx, t, chromedp.Click(chromedp.CSS(`header a[href^="/board/events"]`)),
		chromedp.WaitVisible(chromedp.ID("events")))
	top := read(ctx, t, chromedp.Text(chromedp.CSS("#events tbody tr")))
	if !strings.Contains(top, "dev.dispatchyard.judgment.notes") {
		t.Errorf("the timeline's top row is %q, want the notes", top)
	}
	if all := read(ctx, t, chromedp.Text(chromedp.ID("events"))); !strings.Contains(all, "dev.dispatchyard.answer.recorded") || !strings.Contains(all, high) {
		t.Errorf("the timeline does not show the answer to %s", high)
	}

	// The leases page: with no machine, two steps wait, the urgent one
	// first, each with its place and why it waits.
	call, stop := as.connectVia(t, ca, base+"/mcp", "")
	var reg struct {
		SessionID string `json:"session_id"`
	}
	call("register", map[string]any{}, &reg)
	var leases []string
	for _, urgency := range []string{"low", "high"} {
		var out struct {
			LeaseID string `json:"lease_id"`
			Place   int    `json:"place"`
		}
		call("request_lease", map[string]any{"session_id": reg.SessionID, "kind": "test", "repo": "acme/app",
			"command": "make check", "urgency": urgency, "output_version": "v2"}, &out)
		leases = append(leases, out.LeaseID)
	}
	stop()
	do(ctx, t, chromedp.Click(chromedp.CSS(`header a[href^="/board/leases"]`)),
		chromedp.WaitVisible(chromedp.ID("queue")))
	rows = nil
	for _, n := range read(ctx, t, chromedp.Nodes(chromedp.CSSAll("#queue tbody tr"))) {
		rows = append(rows, n.AttributeValue("id"))
	}
	if want := []string{"lease-" + leases[1], "lease-" + leases[0]}; !slices.Equal(rows, want) {
		t.Errorf("the queue's rows = %v, want the urgent step first: %v", rows, want)
	}
	first := read(ctx, t, chromedp.Text(chromedp.ID("lease-"+leases[1])))
	for _, want := range []string{"1", "high", "make check", "no machine has reported its room"} {
		if !strings.Contains(first, want) {
			t.Errorf("the queue's first row reads %q, want it to show %q", first, want)
		}
	}

	for _, m := range messages() {
		if m.IsException() || m.Source == "security" || (m.Type == chromedp.ConsoleError && m.Source == "") {
			t.Errorf("the browser's console: %s (%s)", m, m.URL)
		}
	}
}

// startChrome starts headless Chrome for the test and returns its context,
// which the test's cleanup closes. With no Chrome that starts, it skips
// the test, except in CI, where it fails it.
func startChrome(t *testing.T) context.Context {
	t.Helper()
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		// The browser opens only this test's servers on 127.0.0.1, whose
		// certificates a CA made for the test signs.
		chromedp.IgnoreCertErrors,
		chromedp.Flag("no-proxy-server", true),
		// Ubuntu 24.04, as on the CI runners, stops unprivileged user
		// namespaces, so Chrome's sandbox cannot start there. The browser
		// only loads this test's own pages, which hold the test's own text.
		chromedp.NoSandbox,
	)
	if bin := os.Getenv(chromeBinEnv); bin != "" {
		opts = append(opts, chromedp.ExecPath(bin))
	}
	// A busy CI runner can take more than chromedp's default 30s to bring
	// Chrome up, and a start can hang there once in a while, so the test
	// waits longer and tries a second time before it gives up.
	opts = append(opts, chromedp.StartTimeout(chromeStartTimeout))
	var ctx context.Context
	var err error
	for range chromeStarts {
		if ctx, err = tryChrome(t, opts); err == nil || !errors.Is(err, chromedp.ErrStartTimeout) {
			break
		}
		t.Logf("Chrome did not start in time, trying again: %v", err)
	}
	if err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("no browser to drive the board with: CI needs Google Chrome: %v", err)
		}
		t.Skipf("no browser to drive the board with: install Chrome, or set %s to one: %v", chromeBinEnv, err)
	}
	return ctx
}

// chromeStartTimeout is how long one start of Chrome may take, and
// chromeStarts how many times startChrome tries.
const (
	chromeStartTimeout = 90 * time.Second
	chromeStarts       = 2
)

// tryChrome starts Chrome once with opts. The test's cleanup closes it,
// whether it started or not.
func tryChrome(t *testing.T, opts []chromedp.ExecAllocatorOption) (context.Context, error) {
	t.Helper()
	// t.Context ends before the cleanup, which closes the browser.
	actx, cancelAlloc := chromedp.NewExecAllocator(context.WithoutCancel(t.Context()), opts...)
	ctx, cancel := chromedp.NewContext(actx)
	t.Cleanup(func() {
		cancel()
		cancelAlloc()
	})
	return ctx, chromedp.Do(ctx)
}

// consoleOf collects the messages of the browser's console from now on;
// the func it returns gives those so far.
func consoleOf(ctx context.Context, t *testing.T) func() []chromedp.ConsoleMessage {
	t.Helper()
	var mu sync.Mutex
	var got []chromedp.ConsoleMessage
	stream := chromedp.Console(ctx)
	go func() {
		for m, err := range stream {
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, m)
			mu.Unlock()
		}
	}()
	return func() []chromedp.ConsoleMessage {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// stepTimeout bounds each run of steps in the browser.
const stepTimeout = 30 * time.Second

// do runs steps in the browser, or fails the test.
func do(ctx context.Context, t *testing.T, steps ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("in the browser: %v", err)
	}
}

// read runs an action that reads the page, or fails the test.
func read[T any](ctx context.Context, t *testing.T, a chromedp.Action[T]) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	v, err := chromedp.Run(ctx, a)
	if err != nil {
		t.Fatalf("in the browser: %v", err)
	}
	return v
}

// agentAS is an OAuth authorization server for the broker's agents, on a
// loopback TLS listener with a certificate from the test CA: its metadata,
// its signing key, and the tokens it signs in the test.
type agentAS struct {
	url string
	key jose.JSONWebKey
}

func startAgentAS(t *testing.T, dir string, ca *testCA) *agentAS {
	t.Helper()
	certFile, keyFile := ca.issue(t, dir, "agent-as")
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	as := &agentAS{key: jose.JSONWebKey{Key: k, KeyID: "agent-as-key-1", Algorithm: string(jose.ES256), Use: "sig"}}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": as.url, "jwks_uri": as.url + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{as.key.Public()}})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	as.url = srv.URL
	return as
}

// token returns an access token for the agent build-bot, issued for
// resource.
func (as *agentAS) token(t *testing.T, resource string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: as.key},
		(&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": as.url, "sub": "build-bot", "client_id": "build-bot", "aud": resource,
		"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"jti": rand.Text(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// raise registers build-bot at the MCP endpoint resource and raises each
// blocker in its session, in order, and returns their ids.
func (as *agentAS) raise(t *testing.T, ca *testCA, resource string, blockers ...map[string]any) []string {
	t.Helper()
	return as.raiseVia(t, ca, resource, "", blockers...)
}

// raiseVia is raise over connections to the address via, when it is set,
// whatever address resource names.
func (as *agentAS) raiseVia(t *testing.T, ca *testCA, resource, via string, blockers ...map[string]any) []string {
	t.Helper()
	call, stop := as.connectVia(t, ca, resource, via)
	defer stop()
	var reg struct {
		SessionID string `json:"session_id"`
	}
	call("register", map[string]any{}, &reg)
	var ids []string
	for _, args := range blockers {
		args["session_id"] = reg.SessionID
		var out struct {
			BlockerID string `json:"blocker_id"`
		}
		call("raise_blocker", args, &out)
		ids = append(ids, out.BlockerID)
	}
	return ids
}

// mcpCall calls an MCP tool with args and decodes its result into out, or
// fails the test.
type mcpCall func(name string, args map[string]any, out any)

// connectVia connects build-bot to the MCP endpoint resource, over
// connections to the address via when it is set, and returns a func that
// calls its tools and one that ends the connection.
func (as *agentAS) connectVia(t *testing.T, ca *testCA, resource, via string) (mcpCall, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool, MinVersion: tls.VersionTLS12}}
	if via != "" {
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, via)
		}
	}
	client := &http.Client{Transport: bearerToken{token: as.token(t, resource), next: transport}}
	connectCtx, connected := context.WithTimeout(ctx, stepTimeout)
	defer connected()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "build-bot", Version: "test"}, nil).
		Connect(connectCtx, &mcp.StreamableClientTransport{Endpoint: resource, HTTPClient: client}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect to %s: %v", resource, err)
	}
	stop := func() {
		_ = cs.Close()
		cancel()
		transport.CloseIdleConnections()
	}
	call := func(name string, args map[string]any, out any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, stepTimeout)
		defer cancel()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s = (%+v, %v)", name, res, err)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s's result %s: %v", name, b, err)
		}
	}
	return call, stop
}

// bearerToken adds an Authorization header to every request.
type bearerToken struct {
	token string
	next  http.RoundTripper
}

func (b bearerToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}
