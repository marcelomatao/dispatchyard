package httptransport

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// failsafe bounds every wait for the stream, so a broken test fails
// instead of hanging; no test waits for it to run out.
const failsafe = 10 * time.Second

// knownCustomers is a Customers of fixed ids.
type knownCustomers []eventlog.CustomerID

func (k knownCustomers) List(context.Context) ([]customer.Customer, error) {
	out := make([]customer.Customer, 0, len(k))
	for _, id := range k {
		out = append(out, customer.Customer{ID: id})
	}
	return out, nil
}

// appendEvents appends one event of each type to c's log, in order.
func appendEvents(t *testing.T, store eventlog.Store, c eventlog.CustomerID, types ...string) {
	t.Helper()
	for _, typ := range types {
		head, err := store.Head(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		e := eventlog.Event{
			ID: typ + "-" + string(c), Source: "/test", Type: typ, Subject: "s1",
			Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), DataContentType: "application/json",
			Data: []byte(`{"session_id":"s1","question":"SEALED-MARK"}`), Customer: c, Actor: "agent:bot",
			SchemaVersion: 1,
		}
		if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
			t.Fatal(err)
		}
	}
}

// twoCustomers is a log with acme's and globex's events of several kinds.
func twoCustomers(t *testing.T) *memory.Store {
	t.Helper()
	store := memory.New()
	appendEvents(t, store, "acme", agentsession.TypeRegistered, blocker.RaisedType, blocker.AnsweredType,
		agentsession.TypeHeartbeat)
	appendEvents(t, store, "globex", blocker.RaisedType, agentsession.TypeRegistered)
	return store
}

// asCaller serves h to requests as id.
func asCaller(id role.Identity, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(role.NewContext(r.Context(), id)))
	})
}

var viewer = role.NewIdentity("viewer@example.test", 0, role.Viewer)

// eventsServer serves an Events on a loopback listener as caller, with
// heartbeats from ticks.
type eventsServer struct {
	h     *EventStream
	srv   *httptest.Server
	ticks chan time.Time
}

func startEvents(t *testing.T, caller *role.Identity, opts EventsOptions) *eventsServer {
	t.Helper()
	s := &eventsServer{ticks: make(chan time.Time)}
	opts.ticker = func(time.Duration) (<-chan time.Time, func()) { return s.ticks, func() {} }
	s.h = NewEventsHandler(opts)
	var h http.Handler = s.h
	if caller != nil {
		h = asCaller(*caller, h)
	}
	s.srv = httptest.NewServer(h)
	t.Cleanup(func() {
		s.h.Close()
		s.srv.Close()
	})
	return s
}

// message is one server-sent message: its id and data fields, or the
// comment it is.
type message struct {
	id, data, comment string
	hasID             bool
}

// openStream is a stream a test reads.
type openStream struct {
	resp *http.Response
	msgs chan message
}

// open requests the stream with query, sending lastID as Last-Event-ID
// when set, and returns the response; its body is read into msgs when it
// is a stream.
func (s *eventsServer) open(t *testing.T, query, lastID string) *openStream {
	t.Helper()
	return s.openAs(t, "", query, lastID)
}

// openAs opens the stream as open does, with "Test <name>" as the
// Authorization header when name is set.
func (s *eventsServer) openAs(t *testing.T, name, query, lastID string) *openStream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.srv.URL+EventsPath+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	if name != "" {
		req.Header.Set("Authorization", "Test "+name)
	}
	resp, err := s.srv.Client().Do(req) //nolint:bodyclose // closed in the cleanup, once the reader stops
	if err != nil {
		t.Fatal(err)
	}
	st := &openStream{resp: resp, msgs: make(chan message)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(st.msgs)
		sc := bufio.NewScanner(resp.Body)
		var m message
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				select {
				case st.msgs <- m:
				case <-ctx.Done():
					return
				}
				m = message{}
			case strings.HasPrefix(line, ":"):
				m.comment = strings.TrimSpace(line[1:])
			case strings.HasPrefix(line, "id: "):
				m.id, m.hasID = line[len("id: "):], true
			case strings.HasPrefix(line, "data: "):
				m.data = line[len("data: "):]
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
		<-done
	})
	return st
}

// close ends the client's side of the stream.
func (st *openStream) close() { _ = st.resp.Body.Close() }

// next returns the next message, failing the test when the stream ends.
func (st *openStream) next(t *testing.T) message {
	t.Helper()
	select {
	case m, ok := <-st.msgs:
		if !ok {
			t.Fatal("the stream ended")
		}
		return m
	case <-time.After(failsafe):
		t.Fatal("no message")
	}
	return message{}
}

// event returns the next message's CloudEvent, decoded.
func (st *openStream) event(t *testing.T) (map[string]any, string) {
	t.Helper()
	m := st.next(t)
	var ce map[string]any
	if err := json.Unmarshal([]byte(m.data), &ce); err != nil {
		t.Fatalf("message %+v: %v", m, err)
	}
	return ce, m.id
}

// placeOf returns a CloudEvent's customer and position, as "acme:3".
func placeOf(ce map[string]any) string {
	return ce["dycustomer"].(string) + ":" + ce["dyseq"].(string)
}

func TestEventsStreamsOnlyWhatWasAskedFor(t *testing.T) {
	store := twoCustomers(t)
	s := startEvents(t, &viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme", "globex"}})
	st := s.open(t, "?kind=blocker&kind=answer&customer=acme", "")
	if m := st.next(t); m.id != "acme:4" {
		t.Fatalf("first message %+v, want acme's head", m)
	}
	appendEvents(t, store, "globex", blocker.RaisedType)
	appendEvents(t, store, "acme", agentsession.TypeStale, blocker.RaisedType, blocker.AnsweredType)
	var got []string
	for range 2 {
		ce, id := st.event(t)
		got = append(got, placeOf(ce)+" "+id+" "+ce["type"].(string))
	}
	want := []string{"acme:6 acme:6 " + blocker.RaisedType, "acme:7 acme:7 " + blocker.AnsweredType}
	if !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

func TestEventsFollowsEveryVisibleCustomerAndKindByDefault(t *testing.T) {
	store := twoCustomers(t)
	s := startEvents(t, &viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme", "globex"}})
	st := s.open(t, "", "")
	if m := st.next(t); m.id != "acme:4,globex:2" {
		t.Errorf("first message %+v, want both heads", m)
	}
	appendEvents(t, store, "globex", agentsession.TypeHeartbeat)
	ce, id := st.event(t)
	if placeOf(ce) != "globex:3" || id != "acme:4,globex:3" {
		t.Errorf("event %v id %q, want globex's at 3", ce, id)
	}
	appendEvents(t, store, "acme", blocker.AnsweredType)
	if ce, id := st.event(t); placeOf(ce) != "acme:5" || id != "acme:5,globex:3" {
		t.Errorf("event %v id %q, want acme's at 5", ce, id)
	}
}

func TestEventsSendsHeartbeats(t *testing.T) {
	s := startEvents(t, &viewer, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme"}})
	st := s.open(t, "", "")
	st.next(t)
	s.ticks <- time.Now()
	if m := st.next(t); m.comment != "heartbeat" || m.hasID {
		t.Errorf("message %+v, want a heartbeat comment", m)
	}
}

func TestEventsCloseEndsTheStreams(t *testing.T) {
	s := startEvents(t, &viewer, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme"}})
	st := s.open(t, "", "")
	st.next(t)
	s.h.Close()
	select {
	case _, ok := <-st.msgs:
		if ok {
			t.Error("a message after Close")
		}
	case <-time.After(failsafe):
		t.Error("the stream goes on after Close")
	}
	if late := s.open(t, "", ""); late.resp.StatusCode != http.StatusOK {
		t.Errorf("a stream opened after Close: %d", late.resp.StatusCode)
	} else if _, ok := <-late.msgs; ok {
		// The cursor may come before the end.
		if _, ok := <-late.msgs; ok {
			t.Error("a stream opened after Close goes on")
		}
	}
}

// The data is the allowlist's: never sealed content, nor the actor.
func TestEventsSendsNoSealedContent(t *testing.T) {
	store := twoCustomers(t)
	s := startEvents(t, &viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}})
	st := s.open(t, "", "")
	st.next(t)
	appendEvents(t, store, "acme", agentsession.TypeRegistered, blocker.RaisedType, blocker.AnsweredType)
	for range 3 {
		m := st.next(t)
		if m.data == "" || strings.Contains(m.data, "SEALED-MARK") || strings.Contains(m.data, "agent:bot") {
			t.Errorf("event %q holds what the allowlist leaves out", m.data)
		}
	}
}

// A client that resumes with the last id it received gets every event it
// missed, once, and none it had.
func TestEventsResumesFromLastEventID(t *testing.T) {
	store := twoCustomers(t)
	s := startEvents(t, &viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme", "globex"}})
	st := s.open(t, "?kind=blocker&after=acme:0,globex:0", "")
	st.next(t) // the cursor
	ce, last := st.event(t)
	if placeOf(ce) != "acme:2" && placeOf(ce) != "globex:1" {
		t.Fatalf("first event %v", ce)
	}
	st.close()
	appendEvents(t, store, "acme", blocker.RaisedType)
	appendEvents(t, store, "globex", blocker.RaisedType)

	st = s.open(t, "?kind=blocker&after=acme:0,globex:0", last)
	st.next(t)
	got := []string{placeOf(ce)}
	for range 3 {
		ce, _ := st.event(t)
		got = append(got, placeOf(ce))
	}
	slices.Sort(got)
	if want := []string{"acme:2", "acme:5", "globex:1", "globex:3"}; !slices.Equal(got, want) {
		t.Errorf("events across the two streams %v, want %v once each", got, want)
	}
}

// A stream given a cursor starts after it, and a customer the cursor does
// not name from the start of its log; Last-Event-ID wins over after=.
func TestEventsStartsAfterTheCursorGiven(t *testing.T) {
	s := startEvents(t, &viewer, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme", "globex"}})
	for name, c := range map[string]struct {
		query, lastID, first string
		want                 []string
	}{
		"after=":             {"?kind=blocker&after=acme:1", "", "acme:1,globex:0", []string{"acme:2", "globex:1"}},
		"Last-Event-ID":      {"?kind=answer&customer=acme", "acme:1", "acme:1", []string{"acme:3"}},
		"Last-Event-ID wins": {"?kind=agent&customer=acme&after=acme:0", "acme:3", "acme:3", []string{"acme:4"}},
	} {
		t.Run(name, func(t *testing.T) {
			st := s.open(t, c.query, c.lastID)
			if m := st.next(t); m.id != c.first {
				t.Errorf("first message %+v, want the cursor %s", m, c.first)
			}
			var got []string
			for range c.want {
				ce, _ := st.event(t)
				got = append(got, placeOf(ce))
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("events %v, want %v", got, c.want)
			}
		})
	}
}

func TestEventsRefuses(t *testing.T) {
	store := twoCustomers(t)
	noRole := role.NewIdentity("nobody", 0)
	auditor := role.NewIdentity("auditor", 0, role.Auditor)
	for name, c := range map[string]struct {
		caller *role.Identity
		opts   EventsOptions
		query  string
		lastID string
		code   int
		says   string
	}{
		"no caller": {nil, EventsOptions{Log: store, Customers: knownCustomers{"acme"}}, "", "",
			http.StatusUnauthorized, "sign-in"},
		"no role": {&noRole, EventsOptions{Log: store, Customers: knownCustomers{"acme"}}, "", "",
			http.StatusForbidden, "permission"},
		"no log": {&viewer, EventsOptions{Customers: knownCustomers{"acme"}}, "", "",
			http.StatusServiceUnavailable, "not available"},
		"a customer not visible": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?customer=acme&customer=globex", "", http.StatusForbidden, `customer "globex" is not one you may see`},
		"no customer visible": {&auditor, EventsOptions{Log: store, Customers: knownCustomers{}}, "", "",
			http.StatusForbidden, "no customer"},
		"an unknown kind": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?kind=machine", "", http.StatusBadRequest, `unknown kind "machine"`},
		"an unknown parameter": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?kinds=agent", "", http.StatusBadRequest, `unknown parameter "kinds"`},
		"a bad cursor": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?after=acme", "", http.StatusBadRequest, "cursor"},
		"a bad Last-Event-ID": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?after=acme:1", "acme:x", http.StatusBadRequest, "cursor"},
		"a cursor for another customer": {&viewer, EventsOptions{Log: store,
			Customers: knownCustomers{"acme", "globex"}}, "?customer=acme&after=globex:1", "",
			http.StatusBadRequest, "does not follow"},
		"a cursor for a customer not visible": {&viewer, EventsOptions{Log: store,
			Customers: knownCustomers{"acme"}}, "?after=globex:1", "", http.StatusBadRequest, "does not follow"},
		"a position past the log": {&viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}},
			"?after=acme:9", "", http.StatusBadRequest, "past the end"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startEvents(t, c.caller, c.opts)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.srv.URL+EventsPath+c.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.lastID != "" {
				req.Header.Set("Last-Event-ID", c.lastID)
			}
			resp, err := s.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := bufio.NewReader(resp.Body).ReadString(0)
			if resp.StatusCode != c.code || !strings.Contains(body, c.says) {
				t.Errorf("response %d %q, want %d saying %q", resp.StatusCode, body, c.code, c.says)
			}
		})
	}
}

// A stream starts with its cursor: each customer it follows at its head.
func TestEventsStartsAtEachHead(t *testing.T) {
	s := startEvents(t, &viewer, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme", "globex"}})
	for query, want := range map[string]string{
		"":                                       "acme:4,globex:2",
		"?customer=globex":                       "globex:2",
		"?customer=acme&customer=acme":           "acme:4",
		"?kind=agent&kind=blocker&customer=acme": "acme:4",
	} {
		st := s.open(t, query, "")
		if m := st.next(t); st.resp.StatusCode != http.StatusOK || m.id != want || m.data != "" ||
			st.resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Errorf("%q: response %d %q, first message %+v; want the cursor %s alone", query,
				st.resp.StatusCode, st.resp.Header.Get("Content-Type"), m, want)
		}
	}
}

// Every role may follow the stream; an auditor too.
func TestEventsServesEveryRole(t *testing.T) {
	for _, id := range []role.Identity{
		viewer, role.NewIdentity("op", role.LevelB, role.Operator), role.NewIdentity("admin", 0, role.Admin),
		role.NewIdentity("auditor", 0, role.Auditor), role.LocalOwner("uid=1000"),
	} {
		t.Run(id.Name, func(t *testing.T) {
			s := startEvents(t, &id, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme"}})
			st := s.open(t, "", "")
			if m := st.next(t); st.resp.StatusCode != http.StatusOK || m.id != "acme:4" {
				t.Errorf("response %d, first message %+v", st.resp.StatusCode, m)
			}
		})
	}
}

// A stream outlives the server's write timeout, which is for ordinary
// requests: here it runs out before the stream's first write. (The read
// timeout is cleared the same way, but no test can wait for it without a
// clock to move.)
func TestEventsOutlivesTheServerTimeouts(t *testing.T) {
	store := twoCustomers(t)
	s := startEvents(t, &viewer, EventsOptions{Log: store, Customers: knownCustomers{"acme"}})
	s.srv.Close()
	srv := httptest.NewUnstartedServer(asCaller(viewer, s.h))
	srv.Config.WriteTimeout = time.Nanosecond
	srv.Start()
	t.Cleanup(srv.Close)
	s.srv = srv
	st := s.open(t, "", "")
	st.next(t)
	appendEvents(t, store, "acme", blocker.RaisedType)
	if ce, _ := st.event(t); placeOf(ce) != "acme:5" {
		t.Errorf("event %v, want acme's blocker at 5", ce)
	}
}

// A stream goes on for MaxAge, or until its caller's sign-in ends when that
// is sooner, and one opened again after the last id goes on from there.
func TestEventsEndAndGoOnFromTheLastID(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	until := func(end time.Time) role.Identity {
		return viewer.WithSignIn(role.SignIn{Method: role.SignInOIDC, Issuer: "https://idp.example.test", Subject: "v", Expires: end})
	}
	for _, tc := range []struct {
		name   string
		caller role.Identity
		maxAge time.Duration
		want   time.Duration
	}{
		{name: "a sign-in without an end", caller: viewer, want: DefaultMaxAge},
		{name: "a sign-in that ends later", caller: until(now.Add(time.Hour)), want: DefaultMaxAge},
		{name: "a sign-in that ends sooner", caller: until(now.Add(5 * time.Minute)), want: 5 * time.Minute},
		{name: "an age of its own", caller: until(now.Add(time.Hour)), maxAge: time.Minute, want: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := twoCustomers(t)
			ends, lives := make(chan time.Time), make(chan time.Duration, 2) // one for each stream opened
			s := startEvents(t, &tc.caller, EventsOptions{Log: store, Customers: knownCustomers{"acme"}, MaxAge: tc.maxAge,
				now: func() time.Time { return now },
				timer: func(d time.Duration) (<-chan time.Time, func()) {
					lives <- d
					return ends, func() {}
				}})
			st := s.open(t, "", "")
			last := st.next(t).id
			if got := <-lives; got != tc.want {
				t.Errorf("the stream goes on for %v, want %v", got, tc.want)
			}
			select {
			case ends <- now:
			case <-time.After(failsafe):
				t.Fatal("the stream does not wait for its end")
			}
			select {
			case m, ok := <-st.msgs:
				if ok {
					t.Fatalf("a message at the end: %+v", m)
				}
			case <-time.After(failsafe):
				t.Fatal("the stream goes on")
			}
			appendEvents(t, store, "acme", blocker.RaisedType)
			st = s.open(t, "", last)
			st.next(t)
			if ce, _ := st.event(t); placeOf(ce) != "acme:5" {
				t.Errorf("after opening it again: %v, want the event in between", ce)
			}
		})
	}
}

// statusOf requests the stream of h and returns its status; a stream let
// through ends at once.
func statusOf(t *testing.T, h http.Handler) int {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a stream that is let through ends at once
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, EventsPath, nil))
	return rec.Code
}

// One caller may have MaxOpen streams open at once; others are not held
// back, and a stream that ends makes room.
func TestEventsBoundsTheStreamsOpenPerCaller(t *testing.T) {
	ana := role.NewIdentity("ana@example.test", 0, role.Viewer).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://idp.example.test", Subject: "ana"})
	anaAgain := role.NewIdentity("ana", 0, role.Auditor).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://idp.example.test", Subject: "ana"})
	bo := role.NewIdentity("ana@example.test", 0, role.Viewer).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://idp.example.test", Subject: "bo"})
	s := startEvents(t, &ana, EventsOptions{Log: twoCustomers(t), Customers: knownCustomers{"acme"}, MaxOpen: 1})
	st := s.open(t, "", "")
	st.next(t)
	if code := statusOf(t, asCaller(anaAgain, s.h)); code != http.StatusTooManyRequests {
		t.Errorf("a second stream of ana's: %d, want 429", code)
	}
	if code := statusOf(t, asCaller(bo, s.h)); code != http.StatusOK {
		t.Errorf("a stream of bo's, with ana's name: %d, want 200", code)
	}
	st.close()
	deadline := time.Now().Add(failsafe)
	for statusOf(t, asCaller(ana, s.h)) != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("no room for ana after the first stream ended")
		}
		runtime.Gosched()
	}
}

// drain takes the events ready at once, and no more than maxBatch, so a
// burst makes one batch without waiting for more.
func TestDrainTakesWhatIsReady(t *testing.T) {
	read := func(e eventlog.Event) streamed { return streamed{event: e, id: strconv.FormatUint(e.Seq, 10)} }
	events := make(chan eventlog.Event, maxBatch+5)
	for seq := range uint64(maxBatch + 5) {
		events <- eventlog.Event{Seq: seq + 2}
	}
	batch := drain(events, []streamed{read(eventlog.Event{Seq: 1})}, read)
	if len(batch) != maxBatch || batch[0].id != "1" || batch[maxBatch-1].id != strconv.Itoa(maxBatch) {
		t.Errorf("drain took %d events, %+v first; want %d from 1", len(batch), batch[0], maxBatch)
	}
	if len(events) != 6 {
		t.Errorf("%d events left, want the 6 past the batch", len(events))
	}
	if batch := drain(make(chan eventlog.Event), nil, read); len(batch) != 0 {
		t.Errorf("drain of nothing ready = %v", batch)
	}
}
