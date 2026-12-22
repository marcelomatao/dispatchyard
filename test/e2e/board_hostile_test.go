//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// hostileText is one entry of the corpus of hostile agent text that the
// board's unit tests read too.
type hostileText struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Repeat int    `json:"repeat"`
}

// value is the entry's text, repeated when it asks to be.
func (h hostileText) value() string {
	return strings.Repeat(h.Text, max(h.Repeat, 1))
}

// hostileCorpus reads the corpus.
func hostileCorpus(t *testing.T) []hostileText {
	t.Helper()
	b, err := os.ReadFile("../../internal/transport/http/testdata/hostile_text.json")
	if err != nil {
		t.Fatal(err)
	}
	var out []hostileText
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("the corpus: %v", err)
	}
	return out
}

// clip returns the first n characters of s.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// shownAs is s as the page's text holds it: the HTML parser makes every
// CR and CRLF an LF, and the broker writes NUL as U+FFFD.
func shownAs(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "\uFFFD").Replace(s)
}

// hostileBlocker is what the agent wrote from one entry of the corpus: a
// session's label and what it says it is doing, and a blocker in it.
type hostileBlocker struct {
	name                                              string
	label, doing, question, option, holdsUp, evidence string
	source                                            string
	id                                                string
}

// otherOption is the second option of every blocker of the corpus.
const otherOption = "the other option"

// TestE2EBoardShowsHostileTextInChrome raises a blocker over MCP for each
// entry of the corpus of hostile text, from a session labelled with it and
// doing it, while an operator has acme's list open in headless Chrome. The
// list follows the log and shows each question as text. Then each
// blocker's page and answer form, and the agents, events and measures
// pages, show every field as the text it is, and the agents page follows
// a hostile heartbeat. Throughout, no payload ran: the global every
// payload sets stays undefined, no dialog opened, the browser stayed on
// the broker's pages, no element the text names exists, and the console
// shows no exception and no refusal by the content security policy or
// Trusted Types.
func TestE2EBoardShowsHostileTextInChrome(t *testing.T) {
	ctx := startChrome(t)
	messages := consoleOf(ctx, t)
	dialogs := dialogsOf(ctx, t)
	lc := startLiveCluster(t)
	list := lc.base + "/board/blockers?customer=acme"
	do(ctx, t, chromedp.Navigate(list), chromedp.WaitReady(chromedp.ID("blocker-list")),
		chromedp.SetAttributeValue(chromedp.CSS("body"), "data-test-loaded", "list"))

	call, stop := lc.as.connectVia(t, lc.ca, lc.base+"/mcp", lc.brokerAddr)
	defer stop()
	var raised []hostileBlocker
	questions := map[string]bool{}
	for _, h := range hostileCorpus(t) {
		v := h.value()
		b := hostileBlocker{
			name: h.Name, label: clip(v, 128), doing: clip(v, 200), question: clip(v, 2000),
			option: clip(v, 200), holdsUp: clip(v, 1000), evidence: clip(v, 4000), source: clip(v, 500),
		}
		var reg struct {
			SessionID string `json:"session_id"`
		}
		call("register", map[string]any{"label": b.label}, &reg)
		call("heartbeat", map[string]any{"session_id": reg.SessionID, "doing": b.doing}, &struct{}{})
		var out struct {
			BlockerID string `json:"blocker_id"`
		}
		call("raise_blocker", map[string]any{
			"session_id": reg.SessionID, "question": b.question, "options": []string{b.option, otherOption},
			"holds_up": b.holdsUp, "level": "B",
			"evidence": []map[string]any{{
				"seen_at": time.Now().UTC().Format(time.RFC3339), "text": b.evidence, "source": b.source,
			}},
		}, &out)
		b.id = out.BlockerID
		raised = append(raised, b)
		questions[shownAs(b.question)] = true
	}

	// The open list, which shows 50 blockers a page, gained them as they
	// came, without a reload.
	within(ctx, t, catchUpWithin, chromedp.WaitReady(chromedp.CSS("table.blockers tbody tr:nth-child(50)")))
	if mark := read(ctx, t, chromedp.AttributeValue(chromedp.CSS("body"), "data-test-loaded")); mark.Value != "list" {
		t.Error("the list was loaded again: it should change in place")
	}
	s := checkHostilePage(ctx, t, "the live list", list, nil, dialogs)
	if len(s.Texts) != 50 {
		t.Errorf("the live list shows %d questions, want 50", len(s.Texts))
	}
	for _, text := range s.Texts {
		if !questions[text] {
			t.Errorf("the live list shows %q, which is no question the agent asked", text)
		}
	}

	for _, b := range raised {
		blocker := lc.base + "/board/blockers/" + b.id + "?customer=acme"
		do(ctx, t, chromedp.Navigate(blocker), chromedp.WaitReady(chromedp.ID("question")))
		checkHostilePage(ctx, t, b.name+": the blocker", blocker,
			[]string{b.question, b.holdsUp, b.option, otherOption, b.evidence, b.source}, dialogs)
		form := lc.base + "/board/blockers/" + b.id + "/answer?customer=acme"
		do(ctx, t, chromedp.Navigate(form), chromedp.WaitReady(chromedp.CSS("form.once")))
		s := checkHostilePage(ctx, t, b.name+": the answer form", form,
			[]string{b.question, b.option, otherOption}, dialogs)
		if want := []string{shownAs(b.option), otherOption}; !slices.Equal(s.Radios, want) {
			t.Errorf("%s: the answer form's options post %q, want %q", b.name, s.Radios, want)
		}
	}

	agents := lc.base + "/board/agents?customer=acme"
	do(ctx, t, chromedp.Navigate(agents), chromedp.WaitReady(chromedp.ID("sessions")),
		chromedp.SetAttributeValue(chromedp.CSS("body"), "data-test-loaded", "agents"))
	var texts []string
	for _, b := range raised {
		texts = append(texts, b.label, b.doing)
	}
	checkHostilePage(ctx, t, "the agents page", agents, texts, dialogs)
	for _, path := range []string{"/board/events?customer=acme", "/board/measures?customer=acme"} {
		do(ctx, t, chromedp.Navigate(lc.base+path), chromedp.WaitReady(chromedp.CSS("main h1")))
		checkHostilePage(ctx, t, path, lc.base+path, nil, dialogs)
	}

	// The agents page follows heartbeats that say hostile things.
	do(ctx, t, chromedp.Navigate(agents), chromedp.WaitReady(chromedp.ID("sessions")),
		chromedp.SetAttributeValue(chromedp.CSS("body"), "data-test-loaded", "agents"))
	for _, h := range raised[:3] {
		var reg struct {
			SessionID string `json:"session_id"`
		}
		call("register", map[string]any{"label": "again"}, &reg)
		doing := clip(h.doing+" (again)", 200)
		call("heartbeat", map[string]any{"session_id": reg.SessionID, "doing": doing}, &struct{}{})
		showsText(ctx, t, catchUpWithin, shownAs(doing))
	}
	if mark := read(ctx, t, chromedp.AttributeValue(chromedp.CSS("body"), "data-test-loaded")); mark.Value != "agents" {
		t.Error("the agents page was loaded again: it should change in place")
	}
	checkHostilePage(ctx, t, "the live agents page", agents, nil, dialogs)

	for _, m := range messages() {
		if m.IsException() || m.Source == "security" || (m.Type == chromedp.ConsoleError && m.Source == "") {
			t.Errorf("the browser's console: %s (%s)", m, m.URL)
		}
	}
}

// pageState is what checkHostilePage reads of the page in the browser.
type pageState struct {
	// Owned is the type of the global every payload of the corpus sets.
	Owned    string `json:"owned"`
	Location string `json:"location"`
	// Texts are the texts of the elements marked as agent text, and
	// Marked how many elements are inside them.
	Texts  []string `json:"texts"`
	Marked int      `json:"marked"`
	// Foreign are the elements the board never writes, which only agent
	// text could have made.
	Foreign []string `json:"foreign"`
	Scripts []string `json:"scripts"`
	// Links are the addresses of every link, source and form.
	Links  []string `json:"links"`
	Radios []string `json:"radios"`
}

// pageStateJS reads a pageState. It runs from the browser's tools, which
// the page's policy does not govern, and uses no sink of Trusted Types.
const pageStateJS = `(() => ({
  owned: typeof window.dyOwned,
  location: window.location.href,
  texts: Array.from(document.querySelectorAll(".agent-text"), (e) => e.textContent),
  marked: document.querySelectorAll(".agent-text *").length,
  foreign: Array.from(document.querySelectorAll(
    "img, svg, math, iframe, frame, object, embed, style, base, template, xmp, plaintext, noscript, " +
    "meta[http-equiv], link:not([rel=stylesheet][href='/static/board.css'])"), (e) => e.tagName),
  scripts: Array.from(document.scripts, (s) => s.getAttribute("src")),
  links: Array.from(document.querySelectorAll("[href], [src], [action], [srcset], [formaction]"),
    (e) => e.getAttribute("href") ?? e.getAttribute("src") ?? e.getAttribute("action") ??
      e.getAttribute("srcset") ?? e.getAttribute("formaction")),
  radios: Array.from(document.querySelectorAll("input[type=radio]"), (i) => i.value),
}))()`

// checkHostilePage fails the test when the page in the browser, which
// should be at address, shows a sign that agent text ran or made markup,
// or does not show each of want whole as the text of an element marked as
// agent text. It returns what it read.
func checkHostilePage(ctx context.Context, t *testing.T, name, address string, want []string,
	dialogs func() []string,
) pageState {
	t.Helper()
	s := read(ctx, t, chromedp.Evaluate[pageState](pageStateJS))
	if s.Owned != "undefined" {
		t.Errorf("%s: window.dyOwned is %s: a payload ran or made an element", name, s.Owned)
	}
	got, err1 := url.Parse(s.Location)
	wantURL, err2 := url.Parse(address)
	if err1 != nil || err2 != nil || got.Host != wantURL.Host || got.Path != wantURL.Path {
		t.Errorf("%s: the browser is at %s, want %s", name, s.Location, address)
	}
	if s.Marked != 0 || len(s.Foreign) != 0 {
		t.Errorf("%s: agent text made %d elements, and the page has %v", name, s.Marked, s.Foreign)
	}
	if !slices.Equal(s.Scripts, []string{"/static/board.js"}) {
		t.Errorf("%s: the page's scripts are %q, want the board's alone", name, s.Scripts)
	}
	for _, l := range s.Links {
		if !strings.HasPrefix(l, "/") || strings.HasPrefix(l, "//") {
			t.Errorf("%s: the page links to %q, off the broker", name, l)
		}
	}
	for _, w := range want {
		if !slices.Contains(s.Texts, shownAs(w)) {
			t.Errorf("%s: no element shows %q whole", name, shownAs(w))
		}
	}
	if d := dialogs(); len(d) != 0 {
		t.Fatalf("%s: the page opened dialogs %q", name, d)
	}
	return s
}

// showsText waits up to d for an element marked as agent text to hold
// text, or fails the test.
func showsText(ctx context.Context, t *testing.T, d time.Duration, text string) {
	t.Helper()
	q, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	expr := `Array.from(document.querySelectorAll(".agent-text"), (e) => e.textContent).includes(` + string(q) + `)`
	// chromedp.Poll would build its predicate with new Function, which
	// the page's policy refuses: ask the page again at each tick instead.
	timeout := time.After(d)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for !read(ctx, t, chromedp.Evaluate[bool](expr)) {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatalf("the page does not show %q after %v", text, d)
		}
	}
}

// dialogsOf dismisses every dialog a page opens, from now on, and records
// its message; the func it returns gives those so far.
func dialogsOf(ctx context.Context, t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var got []string
	opening := chromedp.Events(ctx, page.JavascriptDialogOpening)
	go func() {
		for e, err := range opening {
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, string(e.Type)+": "+e.Message)
			mu.Unlock()
			// A dialog stops the page until it is closed.
			_, _ = chromedp.Call(ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{})
		}
	}()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}
