package answer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var builder = blocker.Caller{Agent: "builder", Customer: "acme"}

// broker is the agent sessions, the blocker service and the answer service
// on one log.
type broker struct {
	store    *memory.Store
	keys     *sealing.Keyring
	clock    *fakeClock
	sessions *agentsession.Service
	blockers *blocker.Service
	answers  *Service
}

func newBroker(t *testing.T) *broker {
	t.Helper()
	b := &broker{store: memory.New(), keys: newKeyring(t), clock: &fakeClock{now: testNow}}
	b.sessions = agentsession.New(b.store, agentsession.Options{Clock: b.clock.Now})
	b.blockers = blocker.NewService(b.store, b.keys, blocker.Options{Clock: b.clock.Now})
	b.answers = NewService(b.store, b.keys, testSigner(t), ServiceOptions{Clock: b.clock.Now})
	return b
}

// raise raises a blocker of c with two options and a deadline in an hour,
// in a new session, and returns its id.
func (b *broker) raise(t *testing.T, c blocker.Caller, question string) string {
	t.Helper()
	s, err := b.sessions.Register(t.Context(), agentsession.Agent{Customer: c.Customer, Name: c.Agent}, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := b.clock.Now().Add(time.Hour).Format(time.RFC3339)
	r, err := b.blockers.Raise(t.Context(), c, blocker.Input{
		SessionID: s.ID, Question: question, Options: []string{"yes", "no"},
		HoldsUp: "the release", Level: "C", Deadline: &deadline,
		Evidence: []blocker.EvidenceInput{{SeenAt: b.clock.Now().Add(-time.Minute).Format(time.RFC3339Nano), Text: "tests pass"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// given is ana's answer "yes" to blocker id of acme.
func given(id string) Given {
	return Given{
		Customer: "acme", BlockerID: id, Option: "yes", Reason: "the tests pass",
		By: PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: SignIn{Method: OIDC, At: testNow.Add(-time.Minute)},
	}
}

func (b *broker) events(t *testing.T, c eventlog.CustomerID) []eventlog.Event {
	t.Helper()
	events, err := b.store.Read(t.Context(), c, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// An answer is signed, recorded in the blocker's customer's log, and
// verifies against the blocker as it was raised.
func TestServiceAnswerRecordsTheSignedAnswer(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	b.clock.Advance(time.Minute)
	a, err := b.answers.Answer(t.Context(), given(id))
	if err != nil {
		t.Fatal(err)
	}
	events := b.events(t, "acme")
	last := events[len(events)-1]
	if last.Type != RecordedType || last.Subject != id {
		t.Fatalf("the last event is %s of %s, want the answer to %s", last.Type, last.Subject, id)
	}
	back, err := Open(t.Context(), b.keys, "acme", last)
	if err != nil {
		t.Fatal(err)
	}
	if !equalAnswers(back.Answer, a) || back.Reason != "the tests pass" {
		t.Errorf("recorded %+v, returned %+v", back, a)
	}
	raised, err := blocker.Open(t.Context(), b.keys, "acme", events[len(events)-2])
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(a, raised, b.clock.Now(), testKeys(t)); err != nil {
		t.Errorf("the answer does not verify against the raised blocker: %v", err)
	}
	if !a.AnsweredAt.Equal(b.clock.Now()) {
		t.Errorf("answered at %v, want the clock's %v", a.AnsweredAt, b.clock.Now())
	}
}

// A blocker gets one answer: the second is refused and nothing more is
// recorded. So are answers to a missing blocker, to another customer's, past
// the deadline, and answers Sign refuses.
func TestServiceAnswerRefuses(t *testing.T) {
	b := newBroker(t)
	answered := b.raise(t, builder, "Ship it?")
	if _, err := b.answers.Answer(t.Context(), given(answered)); err != nil {
		t.Fatal(err)
	}
	open := b.raise(t, builder, "Tag it?")
	globex := b.raise(t, blocker.Caller{Agent: "builder", Customer: "globex"}, "Ship it?")
	cases := []struct {
		name   string
		given  func() Given
		before time.Duration
		want   error
	}{
		{"a second answer", func() Given { return given(answered) }, 0, ErrAnswered},
		{"a blocker never raised", func() Given { return given("blk_nope") }, 0, ErrNoBlocker},
		{"another customer's blocker", func() Given { return given(globex) }, 0, ErrNoBlocker},
		{"an option it does not offer", func() Given { g := given(open); g.Option = "maybe"; return g }, 0, ErrInvalid},
		{"an answerer below its level", func() Given {
			g := given(open)
			g.By = PersonAnswerer(role.NewIdentity("bo", role.LevelB, role.Operator), "https://id.example.com", "bo")
			return g
		}, 0, ErrNotAllowed},
		{"at its deadline", func() Given { return given(open) }, time.Hour, ErrPastDeadline},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b.clock.Advance(tc.before)
			before := len(b.events(t, "acme"))
			if _, err := b.answers.Answer(t.Context(), tc.given()); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if after := len(b.events(t, "acme")); after != before {
				t.Errorf("the log grew from %d to %d events", before, after)
			}
		})
	}
}

// Two brokers on one log answering the same blocker record one answer.
func TestServiceAnswerOnceAcrossBrokers(t *testing.T) {
	b := newBroker(t)
	other := NewService(b.store, b.keys, testSigner(t), ServiceOptions{Clock: b.clock.Now})
	id := b.raise(t, builder, "Ship it?")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, s := range []*Service{b.answers, other} {
		wg.Go(func() { _, errs[i] = s.Answer(t.Context(), given(id)) })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrAnswered):
			t.Errorf("err = %v, want nil or ErrAnswered", err)
		}
	}
	n := 0
	for _, e := range b.events(t, "acme") {
		if e.Type == RecordedType {
			n++
		}
	}
	if ok != 1 || n != 1 {
		t.Errorf("%d answers accepted and %d recorded, want 1 and 1", ok, n)
	}
}

// Once answered, a blocker is closed: the same question raised again is a
// new blocker, not a repeat of the answered one.
func TestServiceAnsweredBlockerIsNoLongerARepeat(t *testing.T) {
	b := newBroker(t)
	first := b.raise(t, builder, "Ship it?")
	if again := b.raise(t, builder, "Ship it?"); again != first {
		t.Fatalf("before the answer, the same question got %s, want the open %s", again, first)
	}
	if _, err := b.answers.Answer(t.Context(), given(first)); err != nil {
		t.Fatal(err)
	}
	if again := b.raise(t, builder, "Ship it?"); again == first {
		t.Errorf("after the answer, the same question got the answered %s", first)
	}
}

// Without a signing key the service still reads, but answers nothing.
func TestServiceWithoutASigner(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	s := NewService(b.store, b.keys, nil, ServiceOptions{Clock: b.clock.Now})
	if _, err := s.Answer(t.Context(), given(id)); !errors.Is(err, ErrNoSigner) {
		t.Errorf("err = %v, want ErrNoSigner", err)
	}
}

// managerAnswerer is the build manager agent, able to answer level C.
var managerAnswerer = Answerer{Kind: ManagerAgent, Name: "manager", Issuer: "https://as.example.com",
	Subject: "manager-client", MaxLevel: blocker.LevelC}

// An answer with Authorize is decided with the blocker as recorded: the
// answerer Authorize returns signs it, in place of By.
func TestServiceAnswerAuthorizesWithTheBlocker(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	var seen blocker.Blocker
	g := given(id)
	g.SignIn = SignIn{Method: AgentToken, At: testNow.Add(-time.Minute)}
	g.Authorize = func(_ context.Context, bl blocker.Blocker) (Answerer, error) {
		seen = bl
		return managerAnswerer, nil
	}
	a, err := b.answers.Answer(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if seen.ID != id || seen.Agent != "builder" || seen.Customer != "acme" || seen.Level != blocker.LevelC {
		t.Errorf("Authorize saw %+v", seen)
	}
	if a.By != managerAnswerer || a.SignIn.Method != AgentToken {
		t.Errorf("signed by %+v, %v; want the manager agent by token", a.By, a.SignIn.Method)
	}
}

// Authorize's refusal is returned as it is, and comes before anything
// that would tell the caller where the blocker stands: an answered
// blocker, or one past its deadline, is refused as unauthorized first.
func TestServiceAnswerAuthorizeRefusesFirst(t *testing.T) {
	b := newBroker(t)
	answered := b.raise(t, builder, "Ship it?")
	if _, err := b.answers.Answer(t.Context(), given(answered)); err != nil {
		t.Fatal(err)
	}
	open := b.raise(t, builder, "Tag it?")
	errNo := errors.New("no delegation covers it")
	for name, id := range map[string]string{"open": open, "answered": answered} {
		t.Run(name, func(t *testing.T) {
			before := len(b.events(t, "acme"))
			g := given(id)
			g.Authorize = func(context.Context, blocker.Blocker) (Answerer, error) { return Answerer{}, errNo }
			if _, err := b.answers.Answer(t.Context(), g); !errors.Is(err, errNo) {
				t.Errorf("err = %v, want Authorize's", err)
			}
			if after := len(b.events(t, "acme")); after != before {
				t.Errorf("the log grew from %d to %d events", before, after)
			}
		})
	}
	g := given("blk_nope")
	g.Authorize = func(context.Context, blocker.Blocker) (Answerer, error) {
		t.Error("Authorize was called for a blocker the log does not hold")
		return Answerer{}, errNo
	}
	if _, err := b.answers.Answer(t.Context(), g); !errors.Is(err, ErrNoBlocker) {
		t.Errorf("err = %v, want ErrNoBlocker", err)
	}
	// An answerer Authorize lets through is still held to the fixed
	// limits: a manager agent signs nothing at level D.
	g = given(open)
	g.SignIn = SignIn{Method: AgentToken, At: testNow.Add(-time.Minute)}
	g.Authorize = func(context.Context, blocker.Blocker) (Answerer, error) {
		a := managerAnswerer
		a.MaxLevel = blocker.LevelD
		return a, nil
	}
	if _, err := b.answers.Answer(t.Context(), g); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a manager agent at level D: err = %v, want ErrNotAllowed", err)
	}
}

// A person's answer takes the place of the one the blocker has, for the
// agent too, and the event says what gave the one it replaces.
func TestServiceReverse(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	no := given(id)
	no.Option, no.Reason = "no", "the tests ran on another branch"
	if _, err := b.answers.Reverse(t.Context(), no, 1); !errors.Is(err, ErrNotAnswered) {
		t.Fatalf("reversed no answer: %v", err)
	}
	if _, err := b.answers.Answer(t.Context(), given(id)); err != nil {
		t.Fatal(err)
	}
	first, err := b.answers.Wait(t.Context(), builder, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, st, err := b.answers.Blocker(t.Context(), "acme", id)
	if err != nil {
		t.Fatal(err)
	}

	agent := no
	agent.By = Answerer{Kind: ManagerAgent, Name: "lead", Issuer: "acme", Subject: "lead", MaxLevel: blocker.LevelC}
	agent.SignIn.Method = AgentToken
	refused := func(what string, g Given, seq uint64, want error) {
		t.Helper()
		if _, err := b.answers.Reverse(t.Context(), g, seq); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", what, err, want)
		}
	}
	refused("by an agent", agent, st.AnswerSeq, ErrNotAllowed)
	refused("the same answer", given(id), st.AnswerSeq, ErrInvalid)
	refused("another answer than the blocker's", no, st.AnswerSeq-1, ErrReplaced)

	b.clock.Advance(2 * time.Hour) // past the blocker's deadline
	no.SignIn.At = b.clock.Now()
	a, err := b.answers.Reverse(t.Context(), no, st.AnswerSeq)
	if err != nil {
		t.Fatal(err)
	}
	refused("the answer it replaced", given(id), st.AnswerSeq, ErrReplaced)
	got, err := b.answers.Wait(t.Context(), builder, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !equalAnswers(got.Answer, a) || equalAnswers(got.Answer, first.Answer) || a.Option != "no" {
		t.Errorf("the agent gets %+v, want the answer that replaced the first", got.Answer)
	}
	if err := Verify(got.Answer, got.Blocker, b.clock.Now(), testKeys(t)); err != nil {
		t.Errorf("the agent's check: %v", err)
	}
	events := b.events(t, "acme")
	last := events[len(events)-1]
	if id, by, err := GivenBy(last); err != nil || id != last.Subject || by.Kind != Person || by.Subject == "" {
		t.Errorf("GivenBy = %s, %+v, %v", id, by, err)
	}
	if _, _, err := GivenBy(events[0]); !errors.Is(err, ErrMalformed) {
		t.Errorf("GivenBy of another event: %v", err)
	}
	was, err := ReversedOf(last)
	if err != nil || last.Type != ReversedType || was != (Reversed{Kind: "person", Subject: "user-123"}) {
		t.Errorf("the event %s reverses %+v, %v", last.Type, was, err)
	}
	if _, err := ReversedOf(events[len(events)-2]); !errors.Is(err, ErrMalformed) {
		t.Errorf("an answer that reverses nothing: %v", err)
	}
	rec, err := b.answers.Recorded(t.Context(), "acme", id)
	if err != nil || rec.Reason != no.Reason {
		t.Errorf("recorded %+v, %v", rec, err)
	}
	if _, st, _ := b.answers.Blocker(t.Context(), "acme", id); st.Reversals != 1 || st.AnswerSeq != last.Seq {
		t.Errorf("the blocker stands at %+v", st)
	}
}
