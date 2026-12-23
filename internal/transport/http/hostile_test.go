package httptransport

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// hostileText is one entry of the corpus of hostile agent text: markup,
// code, URLs, template syntax, bidi and control characters, server-sent
// fields. The browser tests read the same file.
type hostileText struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Repeat int    `json:"repeat"`
}

// value is the entry's text, repeated when it asks to be.
func (h hostileText) value() string {
	return strings.Repeat(h.Text, max(h.Repeat, 1))
}

// loadHostileText reads the corpus.
func loadHostileText(t *testing.T) []hostileText {
	t.Helper()
	b, err := os.ReadFile("testdata/hostile_text.json")
	if err != nil {
		t.Fatal(err)
	}
	var out []hostileText
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("the corpus: %v", err)
	}
	if len(out) < 40 {
		t.Fatalf("the corpus has %d entries", len(out))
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

// shownAs is s as a browser reads it out of a page: the HTML parser makes
// every CR and CRLF an LF, and the template writes NUL, which HTML does
// not allow, as U+FFFD.
func shownAs(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "\uFFFD").Replace(s)
}

// hostileFields is the agent text one entry fills a blocker and a session
// with, each field as long as the broker takes it.
type hostileFields struct {
	name, label, doing, question, option, holdsUp, evidence, source string
}

// otherOption is the second option of every blocker the corpus raises.
const otherOption = "the other option"

func fieldsOf(s string) hostileFields {
	return hostileFields{
		// An agent's name comes from its token, and lands in the log's
		// actor field, which is bounded in bytes.
		name:  clip(s, 100),
		label: clip(s, agentsession.MaxLabel), doing: clip(s, agentsession.MaxDoing),
		question: clip(s, blocker.MaxQuestionLen), option: clip(s, blocker.MaxOptionLen),
		holdsUp: clip(s, blocker.MaxHoldsUpLen), evidence: clip(s, blocker.MaxEvidenceTextLen),
		source: clip(s, blocker.MaxSourceLen),
	}
}

// seeded is what seedHostile put in a world: an open blocker and an
// answered one.
type seeded struct {
	open, answered string
	// repo and command are the queued lease's step, as the board shows
	// them.
	repo, command string
}

// seedHostile has an agent named after f register a session labelled
// with f, say it is doing f, and raise two blockers of f, one of which an
// operator answers with f's option.
func seedHostile(t *testing.T, w *world, f hostileFields) seeded {
	t.Helper()
	ctx := t.Context()
	a := agentsession.Agent{Customer: "local", Name: f.name, Owner: f.name}
	s, err := w.sessions.Register(ctx, a, f.label)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.sessions.Heartbeat(ctx, a, s.ID, f.doing); err != nil {
		t.Fatal(err)
	}
	// A lease for a step of f, queued since no machine has reported.
	var out seeded
	repo, command := clip(f.question, lease.MaxRepo), clip(f.holdsUp, lease.MaxCommand)
	if _, err := w.leases.Request(ctx, lease.Holder{Customer: "local", SessionID: s.ID, Agent: f.name, Owner: f.name},
		lease.Step{Kind: "test", Repo: repo, Command: command}, lease.Amounts{}); err != nil {
		t.Fatalf("request a lease: %v", err)
	}
	out.repo, out.command = mask.Mask(repo), mask.Mask(command)
	raise := func() string {
		t.Helper()
		source := f.source
		r, err := w.blockers.Raise(ctx, blocker.Caller{Agent: f.name, Customer: "local"}, blocker.Input{
			SessionID: s.ID, Question: f.question, Options: []string{f.option, otherOption},
			HoldsUp: f.holdsUp, Level: "C",
			Evidence: []blocker.EvidenceInput{{
				SeenAt: w.clock.Now().Add(-time.Minute).Format(time.RFC3339), Text: f.evidence, Source: &source,
			}},
		})
		if err != nil || r.Duplicate {
			t.Fatalf("raise = %+v, %v", r, err)
		}
		return r.ID
	}
	// The same question again while the first is open would be the same
	// blocker: the first is answered before the second is raised.
	out.answered = raise()
	ana := testRoles(t).Identity("ana@example.test", []string{"dy-operators"})
	if _, err := w.answers.Answer(ctx, answer.Given{
		Customer: "local", BlockerID: out.answered, Option: f.option, Reason: "the reason",
		By:     answer.PersonAnswerer(ana, "https://id.example.test", "ana"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: w.clock.Now()},
	}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	out.open = raise()
	return out
}

// hostilePages are the pages seedHostile's agent text shows on, by a
// name for each, and the agent text each must show whole.
func hostilePages(s seeded, f hostileFields) []struct {
	name, target string
	want         []string
} {
	q := "?customer=local"
	return []struct {
		name, target string
		want         []string
	}{
		{"open blockers", "/board/blockers" + q, []string{f.question}},
		{"answered blockers", "/board/blockers" + q + "&state=answered", []string{f.question}},
		{"open blocker", "/board/blockers/" + s.open + q,
			[]string{f.question, f.holdsUp, f.option, otherOption, f.evidence, f.source}},
		{"answered blocker", "/board/blockers/" + s.answered + q,
			[]string{f.question, f.holdsUp, f.option, otherOption, f.evidence, f.source}},
		{"answer form", "/board/blockers/" + s.open + "/answer" + q, []string{f.question, f.option, otherOption}},
		{"agents", "/board/agents" + q, []string{f.label, f.doing}},
		{"events", "/board/events" + q, []string{"agent:" + f.name}},
		{"measures", "/board/measures" + q, nil},
		{"leases", "/board/leases" + q, []string{s.repo, s.command}},
		{"machines", "/board/machines" + q, nil},
	}
}

// hostileSections are the live route's views, with the section each
// sends and the agent text it must show whole.
func hostileSections(f hostileFields) []struct {
	view, section string
	want          []string
} {
	return []struct {
		view, section string
		want          []string
	}{
		{"blockers", "blocker-list", []string{f.question}},
		{"agents", "agent-list", []string{f.label, f.doing}},
		{"events", "event-list", []string{"agent:" + f.name}},
	}
}

// Every entry of the corpus, as each field of a blocker and a session an
// agent fills, and as the agent's name, shows on every page and in every
// live section as the plain text it is: each field whole in an element of
// its own, and no element, attribute or address from it. Each page has the
// shape it has for harmless text.
func TestBoardShowsHostileAgentTextAsText(t *testing.T) {
	plain := fieldsOf("plain text")
	shapes := map[string]string{}
	{
		w := newWorld(t)
		s := seedHostile(t, w, plain)
		for _, pg := range hostilePages(s, plain) {
			shapes[pg.name] = shapeOf(hostilePage(t, w, pg.target))
		}
		for _, sec := range hostileSections(plain) {
			shapes["live "+sec.view] = shapeOf(liveSection(t, w, sec.view, sec.section))
		}
	}
	for _, h := range loadHostileText(t) {
		t.Run(h.Name, func(t *testing.T) {
			f := fieldsOf(h.value())
			w := newWorld(t)
			s := seedHostile(t, w, f)
			for _, pg := range hostilePages(s, f) {
				p := hostilePage(t, w, pg.target)
				checkPlainText(t, pg.name, p, shapes[pg.name], pg.want)
				if pg.name == "open blocker" || pg.name == "answered blocker" {
					if got := textOf(p.byID("agent")); got != strings.Join(strings.Fields(shownAs(f.name)), " ") {
						t.Errorf("%s: #agent = %q, want the agent's name", pg.name, got)
					}
				}
				if pg.name == "answer form" {
					checkOptionValues(t, p, []string{f.option, otherOption})
				}
			}
			for _, sec := range hostileSections(f) {
				p := liveSection(t, w, sec.view, sec.section)
				checkPlainText(t, "live "+sec.view, p, shapes["live "+sec.view], sec.want)
			}
		})
	}
}

// liveIDPattern is the id of a live route's message on customer local.
var liveIDPattern = regexp.MustCompile(`^local:[0-9]+$`)

// liveSection opens the live route's view of w's customer local from the
// start of its log, and returns the section of its first message with
// data, which must be a message of the board's own: its id a position in
// the log, and no other field.
func liveSection(t *testing.T, w *world, view, id string) page {
	t.Helper()
	lb := startLive(t, w, anOperatorNow, EventsOptions{})
	st := lb.open(t, livePath+"?"+url.Values{
		"customer": {"local"}, "view": {view}, "after": {"local:0"},
	}.Encode(), "")
	// The first message names where the stream starts, with no data.
	m := st.next(t)
	for m.data == "" {
		m = st.next(t)
	}
	if !liveIDPattern.MatchString(m.id) || m.event != "" || m.hasRetry {
		t.Errorf("live %s: the message has id %q, event %q, retry %q: want the log's position alone",
			view, m.id, m.event, m.retry)
	}
	return section(t, m, id)
}

// hostilePage GETs target as an operator and checks it is a 200 under
// the strict policy. Unlike okPage, it lets a form's value hold text that
// reads as a javascript: URL: checkPlainText checks the addresses.
func hostilePage(t *testing.T, w *world, target string) page {
	t.Helper()
	rec := w.get(t, anOperatorNow, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d:\n%s", target, rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != pagePolicy {
		t.Errorf("GET %s: Content-Security-Policy = %q", target, got)
	}
	return parsePage(t, rec.Body.String())
}

// checkPlainText fails the test when p, a page or section that shows
// agent text, holds code, an element that loads or runs anything but the
// broker's own files, or a link to anywhere but the broker, differs
// from shape, the shape it has for harmless text, or does not show each of
// want whole, as the text of one element marked as agent text.
func checkPlainText(t *testing.T, name string, p page, shape string, want []string) {
	t.Helper()
	for _, n := range p.all("") {
		for _, a := range n.Attr {
			if strings.HasPrefix(strings.ToLower(a.Key), "on") || a.Key == "style" {
				t.Errorf("%s: <%s> has the attribute %s=%q", name, n.Data, a.Key, a.Val)
			}
		}
		switch n.Data {
		case "script":
			if attr(n, "src") != "/static/board.js" || n.FirstChild != nil {
				t.Errorf("%s: a script that is not the broker's: src=%q", name, attr(n, "src"))
			}
		case "link":
			if attr(n, "rel") != "stylesheet" || attr(n, "href") != "/static/board.css" {
				t.Errorf("%s: a <link> that is not the broker's style sheet: %v", name, n.Attr)
			}
		case "meta":
			if attr(n, "charset") == "" && attr(n, "name") != "viewport" {
				t.Errorf("%s: a <meta> the board does not write: %v", name, n.Attr)
			}
		case "style", "base", "iframe", "frame", "object", "embed", "svg", "math", "template", "img":
			t.Errorf("%s: the page has a <%s> element", name, n.Data)
		}
	}
	if got := shapeOf(p); got != shape {
		t.Errorf("%s: the agent's text changed the page's elements or attributes:\n%s\nwant\n%s", name, got, shape)
	}
	for _, n := range p.all("") {
		for _, a := range n.Attr {
			switch a.Key {
			case "href", "src", "action", "data-live-url", "srcset", "formaction", "poster", "data":
				u, err := url.Parse(a.Val)
				if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") ||
					strings.HasPrefix(a.Val, "//") {
					t.Errorf("%s: <%s %s=%q> leads off the broker", name, n.Data, a.Key, a.Val)
				}
			}
		}
	}
	texts := agentTexts(t, name, p)
	for _, s := range want {
		if !slices.Contains(texts, shownAs(s)) {
			t.Errorf("%s: no element shows %q whole; the agent text shown is %q", name, shownAs(s), texts)
		}
	}
}

// agentTexts returns the text of each element marked as agent text, and
// fails the test for one that holds an element.
func agentTexts(t *testing.T, name string, p page) []string {
	t.Helper()
	var out []string
	for _, n := range p.all("") {
		if !slices.Contains(strings.Fields(attr(n, "class")), "agent-text") {
			continue
		}
		var b strings.Builder
		for d := range n.Descendants() {
			switch d.Type {
			case html.ElementNode:
				t.Errorf("%s: agent text holds a <%s>", name, d.Data)
			case html.TextNode:
				b.WriteString(d.Data)
			}
		}
		out = append(out, b.String())
	}
	return out
}

// checkOptionValues fails the test when the answer form's options do not
// post exactly options.
func checkOptionValues(t *testing.T, p page, options []string) {
	t.Helper()
	var got []string
	for _, in := range p.all("input") {
		if attr(in, "type") == "radio" {
			got = append(got, attr(in, "value"))
		}
	}
	want := make([]string, len(options))
	for i, o := range options {
		want[i] = shownAs(o)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the form's options post %q, want %q", got, want)
	}
}

// shapeOf returns p's elements in order, each with the names of its
// attributes, but none of their values or text.
func shapeOf(p page) string {
	var b strings.Builder
	for _, n := range p.all("") {
		keys := make([]string, 0, len(n.Attr))
		for _, a := range n.Attr {
			keys = append(keys, a.Namespace+":"+a.Key)
		}
		sort.Strings(keys)
		b.WriteString("<" + n.Data + " " + strings.Join(keys, " ") + ">\n")
	}
	return b.String()
}
