package mcptransport

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// answerBroker is a tool set on a log, and an answer service that records
// answers to the same log, as the board does.
type answerBroker struct {
	ts      *tools
	clock   *fakeClock
	answers *answer.Service
	signer  *answer.Signer
	keys    *sealing.Keyring
	// waiting gets a value each time the tools start waiting on the log.
	waiting chan struct{}
}

// signalStore is a log that signals each wait on it.
type signalStore struct {
	eventlog.Store
	waiting chan struct{}
}

func (s signalStore) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	s.waiting <- struct{}{}
	return s.Store.Wait(ctx, c, after)
}

func newAnswerBroker(t *testing.T, wait time.Duration) *answerBroker {
	t.Helper()
	store := signalStore{Store: memory.New(), waiting: make(chan struct{}, 64)}
	clock, keys := &fakeClock{now: t0}, testKeys(t)
	seed := sha256.Sum256([]byte("test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	ts := newToolSet(ServerOptions{
		Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3, Keys: keys,
		AnswerWait: wait,
	})
	return &answerBroker{
		ts: ts, clock: clock, signer: signer, keys: keys, waiting: store.waiting,
		answers: answer.NewService(store, keys, signer, answer.ServiceOptions{Clock: clock.Now}),
	}
}

// raise raises a blocker of build-bot's with a deadline in an hour.
func (b *answerBroker) raise(t *testing.T) string {
	t.Helper()
	reg, err := callAs(t, b.ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := raiseInput(reg.SessionID, t0)
	deadline := timestamp(t0.Add(time.Hour))
	in.Deadline = &deadline
	out, err := callAs(t, b.ts.raiseBlocker(), &buildBot, in)
	if err != nil {
		t.Fatal(err)
	}
	return out.BlockerID
}

// answer records ana's answer "yes" to blocker id.
func (b *answerBroker) answer(t *testing.T, id string) answer.Answer {
	t.Helper()
	a, err := b.answers.Answer(t.Context(), answer.Given{
		Customer: buildBot.Customer, BlockerID: id, Option: "yes", Reason: "the tests pass",
		By: answer.PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: b.clock.Now().Add(-time.Minute)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// verify checks out's answer as an agent does: against the blocker v2's
// output carries, trusting the broker's key.
func (b *answerBroker) verify(t *testing.T, id string, out waitForAnswerOut) {
	t.Helper()
	if out.Answer == nil || out.Blocker == nil {
		t.Fatalf("no answer or no blocker in %+v", out)
	}
	blk, err := answer.ParseBlockerWire(id, *out.Blocker)
	if err != nil {
		t.Fatal(err)
	}
	if blk.Question != "Deploy to staging?" || blk.Customer != buildBot.Customer {
		t.Errorf("the blocker sent is %+v", blk)
	}
	a, err := answer.ParseWire(*out.Answer)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := answer.NewKeys(b.signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(a, blk, b.clock.Now(), keys); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

// Before the answer, a call waits up to its bound and says the blocker is
// pending; version 2 adds the blocker as recorded, version 1 does not.
func TestWaitForAnswerPending(t *testing.T) {
	b := newAnswerBroker(t, time.Millisecond)
	id := b.raise(t)
	v1, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id})
	if err != nil {
		t.Fatal(err)
	}
	if v1 != (waitForAnswerOut{BlockerID: id, State: "pending"}) {
		t.Errorf("v1 = %+v", v1)
	}
	v2, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if v2.State != "pending" || v2.Answer != nil || v2.Blocker == nil || v2.Blocker.Question != "Deploy to staging?" {
		t.Errorf("v2 = %+v", v2)
	}
}

// An agent whose blocker's text was removed is told so and not to wait on,
// answered or not.
func TestWaitForAnswerRemovedText(t *testing.T) {
	b := newAnswerBroker(t, time.Millisecond)
	open, answered := b.raise(t), b.raise(t)
	b.answer(t, answered)
	told := func(id, want string) {
		t.Helper()
		if _, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id}); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "try again") {
			t.Errorf("%s: %v, want %q", id, err, want)
		}
	}
	for _, id := range []string{open, answered} {
		if err := b.keys.RemoveRecord(t.Context(), buildBot.Customer, id); err != nil {
			t.Fatal(err)
		}
		told(id, "was removed for good: stop waiting for it, and raise a new blocker")
	}
	last := b.raise(t)
	if err := b.keys.DestroyKey(t.Context(), buildBot.Customer); err != nil {
		t.Fatal(err)
	}
	told(last, "was removed for good: stop waiting for it")
}

// Once answered, every call returns the same signed answer, which verifies
// against the blocker version 2 sends.
func TestWaitForAnswerReturnsTheSameSignedAnswer(t *testing.T) {
	b := newAnswerBroker(t, time.Minute)
	id := b.raise(t)
	b.clock.Advance(5 * time.Minute)
	recorded := b.answer(t, id)
	first, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "answered" || first.Answer == nil || *first.Answer != recorded.Wire() {
		t.Fatalf("first = %+v, want the recorded answer %+v", first, recorded.Wire())
	}
	b.verify(t, id, first)
	again, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Errorf("called again = %+v, %v; want %+v", again, err, first)
	}
	v1, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v1"})
	if err != nil || v1.Blocker != nil || v1.Answer == nil || *v1.Answer != *first.Answer {
		t.Errorf("v1 = %+v, %v", v1, err)
	}

	// Once a person overrules it, every call returns their answer.
	_, st, err := b.answers.Blocker(t.Context(), buildBot.Customer, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.answers.Reverse(t.Context(), answer.Given{
		Customer: buildBot.Customer, BlockerID: id, Option: "no",
		By: answer.PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: b.clock.Now()},
	}, st.AnswerSeq); err != nil {
		t.Fatal(err)
	}
	after, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil || after.Answer == nil || after.Answer.Option != "no" {
		t.Fatalf("after the reversal = %+v, %v", after, err)
	}
	b.verify(t, id, after)
}

// A call that is waiting returns the answer as soon as it is recorded.
func TestWaitForAnswerWakesForTheAnswer(t *testing.T) {
	b := newAnswerBroker(t, time.Minute)
	id := b.raise(t)
	got := make(chan waitForAnswerOut, 1)
	go func() {
		out, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
		if err != nil {
			t.Error(err)
		}
		got <- out
	}()
	recorded := b.answer(t, id)
	out := <-got
	if out.State != "answered" || *out.Answer != recorded.Wire() {
		t.Errorf("out = %+v", out)
	}
	b.verify(t, id, out)
}

// A new call of the agent's for a blocker ends the one it may have left
// open, on a connection that dropped, so that call holds nothing.
func TestWaitForAnswerANewCallEndsTheOldOne(t *testing.T) {
	b := newAnswerBroker(t, time.Minute)
	id := b.raise(t)
	old := make(chan error, 1)
	go func() {
		_, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id})
		old <- err
	}()
	<-b.waiting
	got := make(chan waitForAnswerOut, 1)
	go func() {
		out, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id})
		if err != nil {
			t.Error(err)
		}
		got <- out
	}()
	if err := <-old; err == nil || !strings.Contains(err.Error(), "a newer wait_for_answer call") {
		t.Errorf("the old call: %v, want ended by the newer one", err)
	}
	<-b.waiting
	recorded := b.answer(t, id)
	if out := <-got; out.State != "answered" || *out.Answer != recorded.Wire() {
		t.Errorf("the new call = %+v", out)
	}
	// Other blockers' calls are left alone.
	other := b.raise(t)
	out, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: other, TimeoutSeconds: 1})
	if err != nil || out.State != "pending" {
		t.Errorf("another blocker's call = %+v, %v", out, err)
	}
}

func TestWaitForAnswerAfterTheDeadline(t *testing.T) {
	b := newAnswerBroker(t, time.Minute)
	id := b.raise(t)
	b.clock.Advance(time.Hour)
	out, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id})
	if err != nil || out.State != "expired" || out.Answer != nil {
		t.Errorf("out = %+v, %v; want expired", out, err)
	}
}

// Another agent's blocker is refused like a missing one, and an agent may
// hold only so many calls open.
func TestWaitForAnswerRefusals(t *testing.T) {
	b := newAnswerBroker(t, time.Millisecond)
	id := b.raise(t)
	for name, c := range map[string]struct {
		who Caller
		id  string
	}{
		"another agent's blocker":    {Caller{Customer: "acme", Agent: "docs-bot", Owner: "ops"}, id},
		"another customer's blocker": {Caller{Customer: "globex", Agent: "build-bot", Owner: "ops"}, id},
		"no such blocker":            {buildBot, "blk_nope"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callAs(t, b.ts.waitForAnswer(), &c.who, waitForAnswerIn{BlockerID: c.id})
			if err == nil || err.Error() != "no blocker "+c.id+" of this agent" {
				t.Errorf("wait_for_answer: %v, want no blocker of this agent", err)
			}
		})
	}
	if _, err := callAs(t, b.ts.waitForAnswer(), nil, waitForAnswerIn{BlockerID: id}); err == nil ||
		!strings.Contains(err.Error(), "cannot tell who is calling") {
		t.Errorf("no caller: %v", err)
	}
	for range maxOpenWaits {
		if _, ok := b.ts.waits.enter(buildBot); !ok {
			t.Fatal("could not open a call")
		}
	}
	if _, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id}); err == nil ||
		!strings.Contains(err.Error(), "the most wait_for_answer calls open") {
		t.Errorf("one call too many: %v", err)
	}
}

func TestWaitForAnswerNotAvailable(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	for name, ts := range map[string]*tools{
		"no log":  newToolSet(ServerOptions{Keys: sealing.NewKeyring(nil, nil)}),
		"no keys": newToolSet(ServerOptions{Log: store, Clock: clock.Now}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callAs(t, ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: "blk_1"})
			if err == nil || !strings.Contains(err.Error(), "wait_for_answer is not available") {
				t.Errorf("wait_for_answer: %v", err)
			}
		})
	}
}

// The wait is the shorter of the bound and the agent's timeout.
func TestWaitForAnswerWaitsNoLongerThanItsBound(t *testing.T) {
	ts := newToolSet(ServerOptions{AnswerWait: 25 * time.Second})
	for in, want := range map[int]time.Duration{0: 25 * time.Second, 1: time.Second, 3600: 25 * time.Second} {
		if got := ts.answerWaitFor(in); got != want {
			t.Errorf("answerWaitFor(%d) = %s, want %s", in, got, want)
		}
	}
	if got := newToolSet(ServerOptions{}).answerWaitFor(0); got != defaultAnswerWait {
		t.Errorf("the default bound is %s, want %s", got, defaultAnswerWait)
	}
}

// The tool set's answer service signs with the broker's key, when it is
// given one, and records no answer without one.
func TestToolSetSignsAnswersWithTheBrokersKey(t *testing.T) {
	store, clock, keys := memory.New(), &fakeClock{now: t0}, testKeys(t)
	seed := sha256.Sum256([]byte("test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	b := &answerBroker{clock: clock, signer: signer, ts: newToolSet(ServerOptions{
		Log: store, Clock: clock.Now, Keys: keys, Signer: signer, AnswerWait: time.Millisecond,
	})}
	b.answers = b.ts.answers
	id := b.raise(t)
	b.answer(t, id)
	out, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	b.verify(t, id, out)

	unsigned := newToolSet(ServerOptions{Log: store, Clock: clock.Now, Keys: keys})
	if _, err := unsigned.answers.Answer(t.Context(), answer.Given{Customer: buildBot.Customer, BlockerID: id}); !errors.Is(err, answer.ErrNoSigner) {
		t.Errorf("Answer with no signer: %v, want ErrNoSigner", err)
	}
}
