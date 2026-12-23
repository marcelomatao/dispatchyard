//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// showsWithin is how soon a new blocker must show on an open board.
const showsWithin = 10 * time.Second

// catchUpWithin is how soon a board must show what it missed once its
// connection is back: the browser waits a few seconds between tries.
const catchUpWithin = 45 * time.Second

// TestE2EBoardFollowsTheLogAcrossACut drives the board's live updates in
// headless Chrome. The operator opens acme's open blockers; a blocker the
// agent raises shows without a reload within a few seconds. Then the
// network between the browser and the broker is cut, the agent raises two
// more, and once it is back each of the three shows once, still without
// a reload. The timeline, cut in the same way, gains every event of the
// log once. The browser reaches the broker through a proxy the test cuts;
// the agent reaches it directly.
func TestE2EBoardFollowsTheLogAcrossACut(t *testing.T) {
	ctx := startChrome(t)
	messages := consoleOf(ctx, t)
	lc := startLiveCluster(t)
	base, network := lc.base, lc.network
	// Signing in: Dex's test connector sends the browser straight back to
	// the list, which is empty.
	do(ctx, t, chromedp.Navigate(base+"/board/blockers?customer=acme"),
		chromedp.WaitVisible(chromedp.ID("blocker-list")),
		chromedp.SetAttributeValue(chromedp.CSS("body"), "data-test-loaded", "list"))
	if rows := count(ctx, t, "table.blockers tbody tr"); rows != 0 {
		t.Fatalf("acme's list has %d rows before any blocker", rows)
	}

	first := lc.raise(t, "Rerun the <i>flaky</i> test?")
	within(ctx, t, showsWithin, chromedp.WaitVisible(chromedp.ID("blocker-"+first)))
	if q := read(ctx, t, chromedp.Text(chromedp.CSS("#blocker-"+first+" a"))); q != "Rerun the <i>flaky</i> test?" {
		t.Errorf("the new blocker's question reads %q, want the agent's text as it is", q)
	}
	if n := count(ctx, t, "#blocker-list i"); n != 0 {
		t.Error("the agent's text made markup in the live list")
	}

	network.cut(t)
	missed := []string{lc.raise(t, "Roll back the canary?"), lc.raise(t, "Tag the release?")}
	// The browser cannot have them while the network is cut.
	for _, id := range missed {
		if n := count(ctx, t, "#blocker-"+id); n != 0 {
			t.Fatalf("blocker %s shows while the network is cut: the test does not cut it", id)
		}
	}
	network.restore()
	for _, id := range missed {
		within(ctx, t, catchUpWithin, chromedp.WaitVisible(chromedp.ID("blocker-"+id)))
	}
	for _, id := range append([]string{first}, missed...) {
		if n := count(ctx, t, "#blocker-"+id); n != 1 {
			t.Errorf("blocker %s shows %d times, want once", id, n)
		}
	}
	if rows := count(ctx, t, "table.blockers tbody tr"); rows != 3 {
		t.Errorf("the list has %d rows, want the 3 blockers", rows)
	}
	if mark := read(ctx, t, chromedp.AttributeValue(chromedp.CSS("body"), "data-test-loaded")); mark.Value != "list" {
		t.Error("the list was loaded again: it should change in place")
	}

	// The timeline, newest first, across another cut.
	do(ctx, t, chromedp.Navigate(base+"/board/events?customer=acme"),
		chromedp.WaitVisible(chromedp.ID("events")),
		chromedp.SetAttributeValue(chromedp.CSS("body"), "data-test-loaded", "timeline"))
	network.cut(t)
	last := lc.raise(t, "Ship it?")
	network.restore()
	within(ctx, t, catchUpWithin,
		chromedp.WaitVisible(chromedp.Search(`//table[@id="events"]//tr[1]//code[text()="`+last+`"]`)))
	var seqs []int
	for _, n := range read(ctx, t, chromedp.Nodes(chromedp.CSSAll("#events tbody tr"))) {
		seq, err := strconv.Atoi(strings.TrimPrefix(n.AttributeValue("id"), "event-"))
		if err != nil {
			t.Fatalf("a timeline row with the id %q", n.AttributeValue("id"))
		}
		seqs = append(seqs, seq)
	}
	for i, seq := range seqs {
		if want := len(seqs) - i; seq != want {
			t.Fatalf("the timeline's rows are %v, want every event of the log once, newest first", seqs)
		}
	}
	if mark := read(ctx, t, chromedp.AttributeValue(chromedp.CSS("body"), "data-test-loaded")); mark.Value != "timeline" {
		t.Error("the timeline was loaded again: it should change in place")
	}

	for _, m := range messages() {
		// A request cut by the test fails with a network error, which the
		// browser logs; nothing else may.
		if m.IsException() || m.Source == "security" || (m.Type == chromedp.ConsoleError && m.Source == "") {
			t.Errorf("the browser's console: %s (%s)", m, m.URL)
		}
	}
}

// liveCluster is a cluster-mode broker that signs people in through Dex,
// in the group "authors", made operators, behind a network the test can
// cut, and an agent of customer acme that reaches the broker directly.
type liveCluster struct {
	// base is the broker's address as people reach it, through network.
	base       string
	brokerAddr string
	ca         *testCA
	as         *agentAS
	network    *cutProxy
}

func startLiveCluster(t *testing.T) *liveCluster {
	t.Helper()
	dir := t.TempDir()
	lc := &liveCluster{ca: newTestCA(t, dir)}
	lc.as = startAgentAS(t, dir, lc.ca)
	// People reach the broker through network, which the test can cut;
	// the agent reaches it directly, at brokerAddr.
	lc.network = holdAddr(t)
	broker := holdAddr(t)
	lc.brokerAddr = broker.addr()
	lc.network.forwardTo(lc.brokerAddr)
	d := startDexWith(t, dir, lc.ca, freeAddr(t), lc.network.addr(), map[string]string{"MockCallback": "yes"})
	lc.base = "https://" + lc.network.addr()
	startClusterBrokerWith(t, dir, lc.ca, broker, d.issuer, brokerOptions{
		settings: map[string]string{
			"oidc_groups_scope": "groups",
			"public_url":        lc.base,
			"mcp_resource":      lc.base + "/mcp",
		},
		roles:       `{"groups": [{"group": "authors", "roles": ["operator"], "max_level": "D"}]}`,
		agentIssuer: lc.as.url,
	})
	return lc
}

// raise raises a blocker of level B asking question, as the agent, and
// returns its id.
func (lc *liveCluster) raise(t *testing.T, question string) string {
	t.Helper()
	return lc.as.raiseVia(t, lc.ca, lc.base+"/mcp", lc.brokerAddr, map[string]any{
		"question": question, "options": []string{"yes", "no"}, "holds_up": "the release", "level": "B",
	})[0]
}

// within runs steps in the browser, failing the test unless they are done
// within d.
func within(ctx context.Context, t *testing.T, d time.Duration, steps ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("in the browser, within %s: %v", d, err)
	}
}

// count returns how many elements the page has that match the CSS
// selector sel.
func count(ctx context.Context, t *testing.T, sel string) int {
	t.Helper()
	return len(read(ctx, t, chromedp.Nodes(chromedp.CSSAll(sel), chromedp.AtLeast(0))))
}

// cutProxy is a network between a client and a server: it passes each TCP
// connection made to its address on to the server's, until the test cuts
// it. Cut, it drops every connection and refuses new ones until restored.
// TLS runs through it end to end.
type cutProxy struct {
	lis net.Listener
	ctx context.Context

	mu     sync.Mutex
	target string // empty until forwardTo names it: connections are dropped
	isCut  bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

// holdAddr holds a loopback port of the kernel's choosing for a broker
// whose address must be named before it starts, in Dex's config and its
// own settings: the broker binds a port of its own, and the proxy passes
// connections on to it once forwardTo names it. The held port is never
// free, so no other test can take it while the broker starts.
func holdAddr(t *testing.T) *cutProxy {
	t.Helper()
	return startCutProxy(t, "127.0.0.1:0", "")
}

// addr is the proxy's own address.
func (p *cutProxy) addr() string {
	return p.lis.Addr().String()
}

// forwardTo passes the connections that come from now on to target.
func (p *cutProxy) forwardTo(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.target = target
}

func startCutProxy(t *testing.T, addr, target string) *cutProxy {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	p := &cutProxy{target: target, lis: lis, ctx: ctx, conns: make(map[net.Conn]struct{})}
	p.wg.Go(p.accept)
	t.Cleanup(func() {
		cancel()
		_ = lis.Close()
		p.cut(t)
		p.wg.Wait()
	})
	return p
}

// cut drops every connection and refuses new ones until restore.
func (p *cutProxy) cut(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.isCut = true
	for c := range p.conns {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("cut a connection: %v", err)
		}
	}
	clear(p.conns)
}

// restore passes new connections on again.
func (p *cutProxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.isCut = false
}

// keep counts c as open, or closes it and returns false when cut.
func (p *cutProxy) keep(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isCut {
		_ = c.Close()
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

// drop closes c and stops counting it.
func (p *cutProxy) drop(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = c.Close()
	delete(p.conns, c)
}

func (p *cutProxy) accept() {
	for {
		c, err := p.lis.Accept()
		if err != nil {
			return
		}
		if p.keep(c) {
			p.wg.Go(func() { p.forward(c) })
		}
	}
}

// forward passes what comes on c to the broker and back, until either
// side ends or the proxy is cut.
func (p *cutProxy) forward(c net.Conn) {
	p.mu.Lock()
	target := p.target
	p.mu.Unlock()
	if target == "" {
		p.drop(c)
		return
	}
	var d net.Dialer
	up, err := d.DialContext(p.ctx, "tcp", target)
	if err != nil {
		p.drop(c)
		return
	}
	if !p.keep(up) {
		p.drop(c)
		return
	}
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		p.drop(dst)
		p.drop(src)
	}
	p.wg.Go(func() { pipe(up, c) })
	pipe(c, up)
}
