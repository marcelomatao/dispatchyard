package httptransport

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// liveBoard is the board with its live route, on a loopback listener, to
// one signed-in person, with heartbeats from ticks.
type liveBoard struct {
	w      *world
	stream *EventStream
	srv    *httptest.Server
	ticks  chan time.Time
}

func startLive(t *testing.T, w *world, s fakeSignIn, opts EventsOptions) *liveBoard {
	t.Helper()
	lb := &liveBoard{w: w, ticks: make(chan time.Time)}
	if opts.Log == nil {
		opts.Log = w.store
	}
	opts.ticker = func(time.Duration) (<-chan time.Time, func()) { return lb.ticks, func() {} }
	lb.stream = NewEventsHandler(opts)
	lb.srv = httptest.NewServer(NewWebHandler(s, testRoles(t), w.board, WithLive(lb.stream)))
	t.Cleanup(func() {
		lb.stream.Close()
		lb.srv.Close()
	})
	return lb
}

// liveStream is a live stream a test reads.
type liveStream struct {
	resp *http.Response
	msgs chan sse
}

// open GETs target from lb, sending lastID as Last-Event-ID when set, and
// reads the body, when it is a stream, as a browser does.
func (lb *liveBoard) open(t *testing.T, target, lastID string) *liveStream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lb.srv.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	client := lb.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req) //nolint:bodyclose // closed in the cleanup, once the reader stops
	if err != nil {
		t.Fatal(err)
	}
	st := &liveStream{resp: resp, msgs: make(chan sse)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(st.msgs)
		readSSE(ctx, resp.Body, st.msgs)
	}()
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
		<-done
	})
	return st
}

// next returns the next message but heartbeats, failing the test when the
// stream ends.
func (st *liveStream) next(t *testing.T) sse {
	t.Helper()
	for {
		select {
		case m, ok := <-st.msgs:
			if !ok {
				t.Fatal("the stream ended")
			}
			if !m.comment {
				return m
			}
		case <-time.After(failsafe):
			t.Fatal("no message")
		}
	}
}

// heartbeat sends a tick and returns what came before its heartbeat. The
// tick goes to any of lb's streams, so the test has st alone open.
func (lb *liveBoard) heartbeat(t *testing.T, st *liveStream) []sse {
	t.Helper()
	lb.ticks <- time.Now()
	var got []sse
	for {
		select {
		case m, ok := <-st.msgs:
			if !ok {
				t.Fatal("the stream ended")
			}
			if m.comment {
				return got
			}
			got = append(got, m)
		case <-time.After(failsafe):
			t.Fatal("no heartbeat")
		}
	}
}

// section parses m's data as the board's script does, in a <template>,
// and returns its one element, which must be the section id.
func section(t *testing.T, m sse, id string) page {
	t.Helper()
	nodes := fragmentNodes(t, m.data)
	if len(nodes) != 1 || attr(nodes[0], "id") != id {
		t.Fatalf("message %+v: want the section %q alone", m, id)
	}
	doc := &html.Node{Type: html.DocumentNode}
	nodes[0].Parent = nil
	doc.AppendChild(nodes[0])
	return page{root: doc}
}

// headCursor returns customer c's head in the live route's id form.
func (w *world) headCursor(t *testing.T, c eventlog.CustomerID) string {
	t.Helper()
	head, err := w.store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return string(c) + ":" + strconv.FormatUint(head.Seq, 10)
}

// A new blocker joins the open list as soon as it is raised, and leaves
// it once answered; each message is the list section as the page renders
// it, with the log's position as its id.
func TestLiveBlockersFollowTheLog(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=blockers", "")
	if m := st.next(t); m.id != "local:0" || m.data != "" {
		t.Fatalf("first message %+v, want the head alone", m)
	}
	if got := st.resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q", got)
	}

	w.raise(t, "acme", blocker.Input{Question: "Acme's?", Options: []string{"yes", "no"}, Level: "D"})
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	m := st.next(t)
	if m.id != w.headCursor(t, "local") {
		t.Errorf("id %q, want local's head %q: acme's events are not local's", m.id, w.headCursor(t, "local"))
	}
	list := section(t, m, "blocker-list")
	if got := rowIDs(list); !slices.Equal(got, []string{id}) {
		t.Errorf("rows %v, want the new blocker", got)
	}
	if strings.Contains(list.text(), "Acme's?") {
		t.Error("local's list shows acme's blocker")
	}
	l, err := newBoard(w.board).listBlockers(t.Context(), "local", stateOpen, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := renderSection("blockers", "blocker-list", l.page); err != nil || m.data != want {
		t.Errorf("the message's data is not the page's section:\n%s\nwant\n%s", m.data, want)
	}

	w.answerAs(t, id)
	if m := st.next(t); len(rowIDs(section(t, m, "blocker-list"))) != 0 || m.id != w.headCursor(t, "local") {
		t.Errorf("after the answer: %+v, want an empty list at the head", m)
	}
}

// A list of answered blockers follows its state too.
func TestLiveBlockersKeepTheirState(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "B", "Rerun?", 0)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=blockers&state=answered", "")
	st.next(t)
	w.answerAs(t, id)
	if got := rowIDs(section(t, st.next(t), "blocker-list")); !slices.Equal(got, []string{id}) {
		t.Errorf("answered rows %v, want %s", got, id)
	}
}

// A blocker whose deadline passes leaves the open list at the next
// heartbeat, though no event marks it; a heartbeat that changes nothing
// sends nothing.
func TestLiveBlockersPastTheirDeadline(t *testing.T) {
	w := newWorld(t)
	soon := w.raiseSimple(t, "C", "Roll back?", 5*time.Minute)
	later := w.raiseSimple(t, "C", "Tag it?", time.Hour)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=blockers", "")
	st.next(t)
	// The first heartbeat learns when the list next changes.
	if got := lb.heartbeat(t, st); len(got) != 1 || !slices.Equal(rowIDs(section(t, got[0], "blocker-list")), []string{soon, later}) {
		t.Fatalf("first heartbeat sent %+v, want the list", got)
	}
	if got := lb.heartbeat(t, st); len(got) != 0 {
		t.Errorf("a heartbeat with nothing changed sent %+v", got)
	}
	w.clock.Advance(10 * time.Minute)
	got := lb.heartbeat(t, st)
	if len(got) != 1 || !slices.Equal(rowIDs(section(t, got[0], "blocker-list")), []string{later}) {
		t.Fatalf("heartbeat past the deadline sent %+v, want the list without %s", got, soon)
	}
	if got[0].id != w.headCursor(t, "local") {
		t.Errorf("id %q, want the head", got[0].id)
	}
}

// The agents page gains a session as it registers.
func TestLiveAgentsFollowTheLog(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=agents", "")
	st.next(t)
	w.register(t, "local", "build-bot", "nightly")
	list := section(t, st.next(t), "agent-list")
	if list.byID("agent-build-bot") == nil || !strings.Contains(list.text(), "nightly") {
		t.Errorf("the agents section %q does not show the new session", list.text())
	}
}

// The timeline gains a row for every event, whatever its type.
func TestLiveTimelineFollowsEveryEvent(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=events", "")
	st.next(t)
	appendEvents(t, w.store, "local", "dev.dispatchyard.test.other")
	list := section(t, st.next(t), "event-list")
	if got := eventSeqs(t, list); !slices.Equal(got, []uint64{1}) || !strings.Contains(list.text(), "dev.dispatchyard.test.other") {
		t.Errorf("timeline rows %v %q, want the new event", got, list.text())
	}
	if strings.Contains(list.text(), "SEALED-MARK") {
		t.Error("the timeline shows an event's data")
	}
}

// An agent's text reaches the browser escaped, as the page has it: it
// makes no markup, and its line breaks start no field of the stream.
func TestLiveFragmentsEscapeAgentText(t *testing.T) {
	hostile := "Ship <img src=x onerror=\"alert(1)\">?\rid: local:0\rretry: 1\r\nevent: evil\ndata: <script>alert(2)</script>\r"
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=blockers", "")
	st.next(t)
	s := w.register(t, "local", "build-bot", hostile)
	w.raise(t, "local", blockerInput(s, hostile))
	m := st.next(t) // the raise; the registration is not the list's
	if m.hasRetry || m.event != "" || m.id != w.headCursor(t, "local") {
		t.Errorf("the agent's text set a field of the stream: %+v", m)
	}
	list := section(t, m, "blocker-list")
	for _, tag := range []string{"img", "script"} {
		if n := list.all(tag); len(n) != 0 {
			t.Errorf("the fragment has a <%s>: the agent's text made markup:\n%s", tag, m.data)
		}
	}
	// The browser reads the same text from the stream as from the page,
	// whose parser turns each CR into LF.
	in := w.okPage(t, aViewerNow, "/board/blockers?customer=local").byID("blocker-list")
	if got, want := sectionHTML(t, list.byID("blocker-list")), sectionHTML(t, in); got != want {
		t.Errorf("from the stream:\n%s\nfrom the page:\n%s", got, want)
	}

	st = lb.open(t, "/board/live?customer=local&view=agents&after=local:0", "")
	st.next(t)
	m = st.next(t)
	if m.hasRetry || m.event != "" || !strings.HasPrefix(m.id, "local:") {
		t.Errorf("the agent's label set a field of the stream: %+v", m)
	}
	if n := section(t, m, "agent-list").all("img"); len(n) != 0 {
		t.Errorf("the agents section has an <img>:\n%s", m.data)
	}
}

// A browser that reconnects with the last id it read gets what it
// missed, every event once, and nothing when it missed nothing.
func TestLiveResumesFromLastEventID(t *testing.T) {
	w := newWorld(t)
	s := w.register(t, "local", "build-bot", "")
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=events", "")
	st.next(t)
	first := w.raise(t, "local", blockerInput(s, "First?"))
	m := st.next(t)
	last := m.id
	if last != w.headCursor(t, "local") {
		t.Fatalf("id %q, want the head", last)
	}
	st.resp.Body.Close()

	var missed []string
	for i := range 3 {
		missed = append(missed, w.raise(t, "local", blockerInput(s, fmt.Sprintf("Missed %d?", i))))
	}
	head := w.headCursor(t, "local")
	st = lb.open(t, "/board/live?customer=local&view=events&after=local:0", last)
	if m := st.next(t); m.id != last || m.data != "" {
		t.Fatalf("first message on resume %+v, want the id it resumed from", m)
	}
	m = st.next(t)
	for m.id != head {
		m = st.next(t)
	}
	if got, want := eventSeqs(t, section(t, m, "event-list")), seqRange(5, 1); !slices.Equal(got, want) {
		t.Errorf("timeline after resume %v, want every event once: %v", got, want)
	}

	blockers := lb.open(t, "/board/live?customer=local&view=blockers&after=local:0", last)
	blockers.next(t)
	m = blockers.next(t)
	for m.id != head {
		m = blockers.next(t)
	}
	got := rowIDs(section(t, m, "blocker-list"))
	slices.Sort(got)
	want := append([]string{first}, missed...)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("blockers after resume %v, want each once: %v", got, want)
	}

	// Resuming at the head sends nothing until the log moves. (A board of
	// its own, so the heartbeat goes to this stream.)
	alone := startLive(t, w, aViewerNow, EventsOptions{})
	st = alone.open(t, "/board/live?customer=local&view=events", head)
	st.next(t)
	if got := alone.heartbeat(t, st); len(got) != 0 {
		t.Errorf("resuming at the head sent %+v", got)
	}
}

// The live route is a page route: a signed-in person whose roles allow
// reading the board, never a bearer, and never a stranger.
func TestLiveRoutePermission(t *testing.T) {
	if p := webPermissions()["GET "+livePath]; p != role.Read {
		t.Errorf("the live route needs %v, want role.Read", p)
	}
	w := newWorld(t)
	for _, c := range []struct {
		name string
		s    fakeSignIn
		want int
	}{
		{"a viewer", aViewerNow, http.StatusOK},
		{"an operator", anOperatorNow, http.StatusOK},
		{"an auditor", person("aud@example.test", []string{"dy-auditors"}, boardNow), http.StatusForbidden},
		{"no role", person("nobody@example.test", nil, boardNow), http.StatusForbidden},
		{"a stranger", fakeSignIn{}, http.StatusSeeOther},
	} {
		t.Run(c.name, func(t *testing.T) {
			lb := startLive(t, w, c.s, EventsOptions{})
			st := lb.open(t, "/board/live?customer=local&view=blockers", "")
			if st.resp.StatusCode != c.want {
				t.Errorf("GET %s = %d, want %d", livePath, st.resp.StatusCode, c.want)
			}
		})
	}
}

func TestLiveRefusesWhatItCannotServe(t *testing.T) {
	w := newWorld(t)
	w.register(t, "local", "build-bot", "")
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	for _, c := range []struct {
		target, lastID string
		want           int
	}{
		{"/board/live?customer=local", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=queue", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=blockers&state=maybe", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=blockers&from=-1", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=agents&state=open", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=machines&from=0", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=events&kind=agent", "", http.StatusBadRequest},
		{"/board/live?customer=local&view=events", "acme:0", http.StatusBadRequest},
		{"/board/live?customer=local&view=events", "local:9", http.StatusBadRequest},
		{"/board/live?customer=local&view=events&after=nonsense", "", http.StatusBadRequest},
		{"/board/live?customer=nobody&view=events", "", http.StatusNotFound},
	} {
		if st := lb.open(t, c.target, c.lastID); st.resp.StatusCode != c.want {
			t.Errorf("GET %s (Last-Event-ID %q) = %d, want %d", c.target, c.lastID, st.resp.StatusCode, c.want)
		}
	}

	// Without a stream to run on, the route answers 503.
	rec := w.get(t, aViewerNow, "/board/live?customer=local&view=events")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a board without live updates = %d, want 503", rec.Code)
	}
}

// The live streams count toward the bound on a person's open streams, and
// end when the stream closes.
func TestLiveStreamsAreBoundedAndClose(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{MaxOpen: 1})
	st := lb.open(t, "/board/live?customer=local&view=events", "")
	st.next(t)
	if again := lb.open(t, "/board/live?customer=local&view=agents", ""); again.resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("a second stream = %d, want 429", again.resp.StatusCode)
	}
	lb.stream.Close()
	select {
	case _, ok := <-st.msgs:
		if ok {
			t.Error("a message after Close")
		}
	case <-time.After(failsafe):
		t.Error("the stream goes on after Close")
	}
}

// A live page's stream ends with the person's session.
func TestALiveStreamEndsWithTheSession(t *testing.T) {
	w := newWorld(t)
	who := aViewerNow
	who.session.ExpiresAt = boardNow.Add(3 * time.Minute)
	lives := make(chan time.Duration, 1)
	lb := startLive(t, w, who, EventsOptions{
		now: func() time.Time { return boardNow },
		timer: func(d time.Duration) (<-chan time.Time, func()) {
			lives <- d
			return nil, func() {}
		},
	})
	lb.open(t, "/board/live?customer=local&view=events", "").next(t)
	if got := <-lives; got != 3*time.Minute {
		t.Errorf("the stream goes on for %v, want the session's three minutes", got)
	}
}

// The machines page shows a machine's new report as it is recorded.
func TestLiveMachinesFollowTheLog(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=machines", "")
	st.next(t)
	if err := w.resources.ReportMachine(t.Context(), "local", "machine:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 8 * gib, Free: 3 * gib},
	}); err != nil {
		t.Fatal(err)
	}
	list := section(t, st.next(t), "machine-list")
	if row := list.byID("machine-builder-1"); row == nil || !strings.Contains(textOf(row), "3.0 of 8.0 GiB") {
		t.Errorf("the machines section %q does not show the report", list.text())
	}
}

// The leases page follows every event, since a machine's report moves the
// queue as much as a lease does, and its answer forms carry the token of
// the person who follows it.
func TestLiveLeasesFollowTheLog(t *testing.T) {
	w := newWorld(t)
	h := w.holder(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, "/board/live?customer=local&view=leases", "")
	st.next(t)
	l, err := w.leases.Request(t.Context(), h, lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	list := section(t, st.next(t), "lease-list")
	if row := list.byID("lease-" + l.ID); row == nil || !strings.Contains(textOf(row), "no machine has reported its room") {
		t.Errorf("the leases section %q does not show the queued step", list.text())
	}
}
