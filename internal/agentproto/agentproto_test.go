package agentproto

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// plugin is an agent_protocol plugin in this process.
type plugin struct {
	agentprotocolv1.AgentProtocolClient
	questions []*agentprotocolv1.Question
	away      []string
	fail      error  // of the calls of Answer,
	failing   string // only for this agent, if set
	calls     int    // of Answer
	given     []*agentprotocolv1.AnswerRequest
}

func (p *plugin) ListQuestions(context.Context, *agentprotocolv1.ListQuestionsRequest, ...grpc.CallOption) (*agentprotocolv1.ListQuestionsResponse, error) {
	return &agentprotocolv1.ListQuestionsResponse{Questions: p.questions, Unreachable: p.away}, nil
}

func (p *plugin) Answer(_ context.Context, r *agentprotocolv1.AnswerRequest, _ ...grpc.CallOption) (*agentprotocolv1.AnswerResponse, error) {
	p.calls++
	if p.fail != nil && (p.failing == "" || p.failing == r.GetAgent()) {
		return nil, p.fail
	}
	p.given = append(p.given, r)
	return &agentprotocolv1.AnswerResponse{}, nil
}

// world is a broker's services on one log, and a plugin.
type world struct {
	t      *testing.T
	store  *memory.Store
	keys   *sealing.Keyring
	signer *answer.Signer
	now    time.Time
	plugin *plugin
	said   strings.Builder
	*Bridge
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	master, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := sealing.OpenFileKeyStore(filepath.Join(dir, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := answer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, store: memory.New(), keys: sealing.NewKeyring(master, wrapped), signer: signer,
		now: time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC), plugin: &plugin{}}
	w.restart()
	return w
}

// restart starts another broker on the same log.
func (w *world) restart() {
	clock := func() time.Time { return w.now }
	w.Bridge = New(Speaker{Name: "a2a", Client: w.plugin, Agents: map[string]bool{"acme/planner": true, "acme/writer": true, "globex/planner": true}},
		[]eventlog.CustomerID{"acme"}, Services{Clock: clock, Logger: slog.New(slog.NewTextHandler(&w.said, nil)),
			Sessions: agentsession.New(w.store, agentsession.Options{Clock: clock, HeartbeatEvery: HeartbeatEvery}),
			Blockers: blocker.NewService(w.store, w.keys, blocker.Options{Clock: clock}),
			Answers:  answer.NewService(w.store, w.keys, w.signer, answer.ServiceOptions{Clock: clock})})
}

func (w *world) sync() {
	w.t.Helper()
	if err := w.Sync(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// raised are the blockers in acme's log, opened.
func (w *world) raised() []blocker.Blocker {
	w.t.Helper()
	all, err := w.Answers.Blockers(w.t.Context(), "acme")
	if err != nil {
		w.t.Fatal(err)
	}
	out := make([]blocker.Blocker, len(all))
	for i, st := range all {
		if out[i], _, err = w.Answers.Blocker(w.t.Context(), "acme", st.ID); err != nil {
			w.t.Fatal(err)
		}
	}
	return out
}

func (w *world) answer(id, option, text string) {
	w.t.Helper()
	by := answer.PersonAnswerer(role.NewIdentity("ana", role.LevelD, role.Operator), "https://id.example.com", "ana")
	if _, err := w.Answers.Answer(w.t.Context(), answer.Given{Customer: "acme", BlockerID: id, Option: option, Text: text, By: by,
		SignIn: answer.SignIn{Method: answer.OIDC, At: w.now}}); err != nil {
		w.t.Fatal(err)
	}
}

func question(id, text string, options ...string) *agentprotocolv1.Question {
	return &agentprotocolv1.Question{Id: id, Customer: "acme", Agent: "planner", Question: text, Options: options,
		AskedAt: timestamppb.New(time.Date(2027, 3, 1, 9, 30, 0, 0, time.UTC))}
}

// What an agent waits on becomes its blocker, a person's unless the agent says
// otherwise; the answer is handed over signed, and once.
func TestAQuestionBecomesABlockerAndGetsItsSignedAnswer(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Which region?", "eu", "us")}
	w.sync()
	w.sync()
	all := w.raised()
	if len(all) != 1 {
		t.Fatalf("%d blockers, want one", len(all))
	}
	b := all[0]
	if b.Agent != "planner" || b.Question != "Which region?" || len(b.Options) != 2 || b.Level != blocker.LevelD || b.HoldsUp == "" ||
		len(b.Evidence) != 1 || !strings.Contains(b.Evidence[0].Text, "since 2027-03-01 09:30 UTC") {
		t.Errorf("the blocker = %+v", b)
	}
	if len(w.plugin.given) != 0 {
		t.Error("an answer was handed over before there was one")
	}

	w.answer(b.ID, "eu", "")
	w.plugin.fail = status.Error(codes.Unavailable, "the agent is away")
	if err := w.Sync(t.Context()); err == nil {
		t.Error("an answer that could not be handed over: no error")
	}
	w.plugin.fail = nil
	w.sync()
	w.sync()
	if len(w.plugin.given) != 1 {
		t.Fatalf("the answer was handed over %d times, want once", len(w.plugin.given))
	}
	got := w.plugin.given[0]
	if got.GetQuestionId() != "task-1:m1" || got.GetCustomer() != "acme" || got.GetAgent() != "planner" || got.GetAnswer() != "eu" {
		t.Errorf("handed over %+v", got)
	}
	// The agent checks it with nothing but the SDK and the broker's key.
	var signed struct {
		BlockerID string         `json:"blocker_id"`
		Answer    verify.Answer  `json:"answer"`
		Blocker   verify.Blocker `json:"blocker"`
	}
	if err := json.Unmarshal(got.GetSignedAnswer(), &signed); err != nil {
		t.Fatal(err)
	}
	pub := w.signer.PublicKey()
	keys, err := verify.NewKeys(verify.Key{ID: pub.ID, PublicKey: pub.Key})
	if err != nil {
		t.Fatal(err)
	}
	v, err := verify.Check(signed.BlockerID, signed.Blocker, signed.Answer, w.now, keys)
	if err != nil || v.Option != "eu" || signed.Blocker.Question != "Which region?" {
		t.Errorf("the signed answer: %+v, %v", v, err)
	}
}

// Another broker goes on from the log: it raises nothing again, and hands over
// an answer it cannot tell was given.
func TestAnotherBrokerGoesOnFromTheLog(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Ship it?")}
	w.sync()
	w.now = w.now.Add(time.Hour) // the session went stale meanwhile
	w.restart()
	w.sync()
	all := w.raised()
	if len(all) != 1 {
		t.Fatalf("%d blockers, want one", len(all))
	}
	w.answer(all[0].ID, "", "Yes, today.")
	w.restart()
	w.sync()
	if len(w.plugin.given) != 1 || w.plugin.given[0].GetAnswer() != "Yes, today." {
		t.Errorf("handed over %+v", w.plugin.given)
	}
	if len(w.raised()) != 1 {
		t.Error("the answered question was raised again")
	}
}

// An answer that the agent could not be given in time is asked for again.
func TestAnAnswerThatCameTooLateIsAskedForAgain(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Ship it?")}
	w.sync()
	w.answer(w.raised()[0].ID, "", "Yes.")
	w.plugin.fail = status.Error(codes.Unavailable, "the agent is away")
	_ = w.Sync(t.Context())
	w.now = w.now.Add(90 * 24 * time.Hour)
	w.plugin.fail = nil
	w.sync()
	all := w.raised()
	if len(all) != 2 || len(w.plugin.given) != 0 {
		t.Fatalf("%d blockers and %d answers, want the question asked again", len(all), len(w.plugin.given))
	}
	w.restart()
	w.sync()
	last := all[0]
	if all[1].RaisedAt.After(last.RaisedAt) {
		last = all[1]
	}
	w.answer(last.ID, "", "Yes, now.")
	w.sync()
	if len(w.plugin.given) != 1 || w.plugin.given[0].GetAnswer() != "Yes, now." || len(w.raised()) != 2 {
		t.Errorf("handed over %+v", w.plugin.given)
	}
}

// The session of a question lives for as long as the question is asked, also
// while its agent cannot be reached, and a question asked again later, with
// an id of its own, is a new one.
func TestAQuestionsSessionLivesWithIt(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Ship it?")}
	w.sync()
	sweeper := agentsession.NewSweeper(w.store, agentsession.SweeperOptions{Clock: func() time.Time { return w.now }, Customers: []eventlog.CustomerID{"acme"}})
	for range 60 * 6 {
		w.now = w.now.Add(20 * time.Second)
		w.sync()
		if n, err := sweeper.Sweep(t.Context()); n != 0 || err != nil {
			t.Fatalf("a session went stale at %s: %v", w.now, err)
		}
	}
	// The registration, the question and a heartbeat every 15 minutes.
	if head, err := w.store.Head(t.Context(), "acme"); err != nil || head.Seq > 2+8 {
		t.Errorf("two hours of waiting are %d events, %v", head.Seq, err)
	}
	var sessions []agentsession.Session
	if err := w.Sessions.Read(t.Context(), "acme", func(v *agentsession.View) { sessions = v.Sessions() }); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || !w.now.Before(sessions[0].StaleAt) || sessions[0].Owner != "a2a" {
		t.Errorf("the sessions = %+v at %s", sessions, w.now)
	}
	asked := w.plugin.questions
	w.plugin.questions, w.plugin.away = nil, []string{"acme/planner"}
	w.sync()
	if len(w.asked) != 1 {
		t.Error("the question of an agent out of reach was forgotten")
	}
	w.plugin.away = nil
	w.sync()
	if len(w.asked) != 0 {
		t.Error("a question no longer asked is still kept")
	}
	w.answer(w.raised()[0].ID, "", "No.")
	asked[0].Id = "task-1:m2"
	w.plugin.questions = asked
	w.sync()
	if len(w.raised()) != 2 || len(w.plugin.given) != 0 {
		t.Errorf("asked again: %d blockers, %d answers", len(w.raised()), len(w.plugin.given))
	}
}

// A question whose blocker's text was removed is left alone while its agent
// goes on asking, by the same broker and by one that takes over. The agent's
// other questions go on.
func TestAQuestionWhoseTextWasRemovedIsNotRaisedAgain(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Call Ana at home?")}
	w.sync()
	gone := w.raised()[0]
	if err := w.keys.RemoveRecord(t.Context(), "acme", gone.ID); err != nil {
		t.Fatal(err)
	}
	w.plugin.questions = append(w.plugin.questions, question("task-2:m1", "Ship it?"))
	w.sync()
	w.restart()
	w.sync()
	w.sync()
	all, err := w.Answers.Blockers(t.Context(), "acme")
	if err != nil || len(all) != 2 || all[0].ID != gone.ID {
		t.Fatalf("the blockers: %+v, %v; want the removed one and the other question's", all, err)
	}
	if b, _, err := w.Answers.Blocker(t.Context(), "acme", all[1].ID); err != nil || b.Question != "Ship it?" {
		t.Errorf("the other question: %+v, %v", b, err)
	}
}

// A question whose session every view has forgotten is still found, by a broker
// that goes on, one that starts and one that takes over: it is raised once,
// and gets its answer.
func TestAQuestionOutlivesItsSession(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Ship it?")}
	w.sync()
	clock := func() time.Time { return w.now }
	others := agentsession.New(w.store, agentsession.Options{Clock: clock})
	sweeper := agentsession.NewSweeper(w.store, agentsession.SweeperOptions{Clock: clock, Customers: []eventlog.CustomerID{"acme"}})
	for range 4 { // each a time long enough for the question's session to go stale too
		for range 500 {
			if _, err := others.Register(t.Context(), agentsession.Agent{Customer: "acme", Name: "build-bot", Owner: "ana"}, ""); err != nil {
				t.Fatal(err)
			}
		}
		w.now = w.now.Add(2 * time.Hour)
		if _, err := sweeper.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	first := w.raised()[0]
	if err := others.Read(t.Context(), "acme", func(v *agentsession.View) {
		if _, ok := v.Session(first.SessionID); ok {
			t.Error("the question's session is not forgotten: the test says nothing")
		}
	}); err != nil {
		t.Fatal(err)
	}
	w.sync() // the same broker
	w.restart()
	w.sync()
	w.answer(first.ID, "", "Yes.")
	w.restart()
	w.sync()
	if n := len(w.raised()); n != 1 || len(w.plugin.given) != 1 || w.plugin.given[0].GetAnswer() != "Yes." {
		t.Errorf("%d blockers, handed over %+v; want one, and its answer once", n, w.plugin.given)
	}
}

// Two tasks of one agent that ask the same words get an answer each.
func TestTheSameWordsInTwoTasksAreTwoQuestions(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Deploy?", "yes", "no"), question("task-2:m1", "Deploy?", "yes", "no")}
	w.sync()
	all := w.raised()
	if len(all) != 2 || all[0].Question != "Deploy?" || !strings.HasPrefix(all[1].Question, "Deploy? (in another task: ") {
		t.Fatalf("raised %+v", all)
	}
	w.answer(all[1].ID, "no", "")
	w.sync()
	if len(w.plugin.given) != 1 || w.plugin.given[0].GetQuestionId() != "task-2:m1" {
		t.Errorf("handed over %+v", w.plugin.given)
	}
}

// A plugin speaks only for the agents it was granted, and what an agent gets
// wrong beside its question does not lose the question.
func TestWhatAPluginSaysIsChecked(t *testing.T) {
	w := newWorld(t)
	of := func(customer, agent, id, text string) *agentprotocolv1.Question {
		return &agentprotocolv1.Question{Id: id, Customer: customer, Agent: agent, Question: text}
	}
	odd := question("odd", strings.Repeat("é", blocker.MaxQuestionLen+5), "only one")
	odd.Level, odd.Kind, odd.HoldsUp = "Z", "Not A Kind", strings.Repeat("h", blocker.MaxHoldsUpLen+1)
	w.plugin.questions = []*agentprotocolv1.Question{of("acme", "build-bot", "1", "Someone else's?"), of("globex", "planner", "2", "Not served?"),
		of("acme", "planner", "", "No id?"), of("acme", "planner", strings.Repeat("x", 501), "Long id?"), of("acme", "planner", "3", "  "), odd}
	w.sync()
	w.sync()
	all := w.raised()
	if len(all) != 1 || len([]rune(all[0].Question)) != blocker.MaxQuestionLen || all[0].Options != nil || all[0].Level != blocker.LevelD || all[0].Kind != "" {
		t.Errorf("raised %d: %+v", len(all), all)
	}
	if n := strings.Count(w.said.String(), "a question was left out"); n != 5 {
		t.Errorf("said %d times that a question was left out, want once for each of 5:\n%s", n, w.said.String())
	}
}

// Other words are another question, also with the same id, and so are the same
// for another repository or of another kind: they do not get the
// answer to the ones before, not from another broker either.
func TestAnAnswerIsForItsWords(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("task-1", "Delete the old index?", "yes", "no")}
	w.sync()
	w.answer(w.raised()[0].ID, "yes", "")
	elsewhere, ofAKind := question("task-1", "Delete the old index?", "yes", "no"), question("task-1", "Delete the old index?", "yes", "no")
	elsewhere.Repo, ofAKind.Kind = "acme/prod", "delete-index"
	for i, q := range []*agentprotocolv1.Question{question("task-1", "Delete the database?", "yes", "no"),
		question("task-1", "Delete the old index?", "yes", "later"), elsewhere, ofAKind} {
		w.plugin.questions = []*agentprotocolv1.Question{q}
		if i%2 == 1 {
			w.restart()
		}
		w.sync()
		if n := len(w.raised()); n != i+2 || len(w.plugin.given) != 0 {
			t.Fatalf("%q: %d blockers and %d answers, want %d and none", q.GetQuestion(), n, len(w.plugin.given), i+2)
		}
	}
}

// Words said once more, under another id, are the same question until they
// were answered, and then asked again.
func TestTheSameWordsSaidOnceMore(t *testing.T) {
	w := newWorld(t)
	say := func(id string, at time.Time) {
		q := question(id, "Ship it?")
		q.Subject, q.AskedAt = "task-1", timestamppb.New(at)
		w.plugin.questions = []*agentprotocolv1.Question{q}
		w.sync()
	}
	check := func(when string, blockers int, given ...string) {
		t.Helper()
		var got []string
		for _, g := range w.plugin.given {
			got = append(got, g.GetQuestionId())
		}
		if n := len(w.raised()); n != blockers || !slices.Equal(got, given) {
			t.Fatalf("%s: %d blockers, answered %v; want %d and %v", when, n, got, blockers, given)
		}
	}
	last := func() string {
		all, err := w.Answers.Blockers(t.Context(), "acme")
		if err != nil {
			t.Fatal(err)
		}
		return all[len(all)-1].ID
	}
	start := w.now
	say("m1", start)
	say("m2", start)
	w.restart()
	say("m3", start)
	check("still open", 1)
	w.now = w.now.Add(time.Minute)
	w.answer(last(), "", "Yes.")
	say("m4", w.now)
	check("answered while it was open", 1, "m4")
	w.now = w.now.Add(time.Minute)
	say("m5", w.now)
	check("asked again after its answer", 2, "m4")

	// Another broker cannot tell what the one before handed over, so it goes by
	// when the question was asked.
	w.now = w.now.Add(time.Minute)
	w.answer(last(), "", "Yes, once more.")
	w.restart()
	say("m6", w.now.Add(-time.Second))
	check("asked before the answer", 2, "m4", "m6")
	w.restart()
	w.now = w.now.Add(time.Minute)
	say("m7", w.now)
	check("asked after it", 3, "m4", "m6")
}

// An agent that an answer cannot be handed to is tried once in a Sync, and the
// others get theirs.
func TestAnAgentThatTakesNoAnswerHoldsUpNoOther(t *testing.T) {
	w := newWorld(t)
	ofWriter := question("w1", "And this?")
	ofWriter.Agent = "writer"
	w.plugin.questions = []*agentprotocolv1.Question{question("1", "One?"), question("2", "Two?"), question("3", "Three?"), ofWriter}
	w.sync()
	for _, b := range w.raised() {
		w.answer(b.ID, "", "Yes.")
	}
	w.plugin.fail, w.plugin.failing = status.Error(codes.Unavailable, "away"), "planner"
	w.plugin.questions = append([]*agentprotocolv1.Question{question("0", "Zero?")}, w.plugin.questions...)
	if err := w.Sync(t.Context()); err == nil || w.plugin.calls != 2 || len(w.plugin.given) != 1 || w.plugin.given[0].GetAgent() != "writer" {
		t.Errorf("%d calls, handed over %+v, %v; want one call for each agent", w.plugin.calls, w.plugin.given, err)
	}
	if n := len(w.raised()); n != 4 {
		t.Errorf("%d questions, want the new one of that agent to wait too", n)
	}
	w.plugin.fail = nil
	w.sync()
	if n := len(w.raised()); len(w.plugin.given) != 4 || n != 5 {
		t.Errorf("%d answers and %d questions in the end, want 4 and 5", len(w.plugin.given), n)
	}
}

// Each agent has room of its own: 20 open questions and 30 new ones in an hour,
// whatever else it says and whichever broker it is.
func TestAnAgentsQuestionsAreLimited(t *testing.T) {
	w := newWorld(t)
	var all []*agentprotocolv1.Question
	for i := range 600 {
		all = append(all, question(fmt.Sprint("blank", i), " "))
	}
	for i := range 60 {
		all = append(all, question(fmt.Sprint("q", i), fmt.Sprintf("Number %d?", i)))
	}
	ofWriter := question("w1", "And this?")
	ofWriter.Agent = "writer"
	w.plugin.questions = append(slices.Clone(all), ofWriter)
	of := func(agent string) (ids []string) {
		for _, b := range w.raised() {
			if b.Agent == agent {
				ids = append(ids, b.ID)
			}
		}
		return ids
	}
	w.sync()
	w.sync()
	w.restart()
	w.sync()
	if p, wr := len(of("planner")), len(of("writer")); p != 20 || wr != 1 {
		t.Fatalf("%d questions of the one agent and %d of the other, want 20 and 1", p, wr)
	}
	if n := strings.Count(w.said.String(), "an agent asks more than is raised"); n != 2 {
		t.Errorf("said %d times that the rest waits, want once by each broker", n)
	}
	for _, id := range of("planner") {
		w.answer(id, "", "Yes.")
	}
	w.sync()
	w.restart()
	w.plugin.questions = append(all[620:], ofWriter)
	w.sync()
	if n := len(of("planner")); n != 30 {
		t.Errorf("%d questions in the first hour, want 30", n)
	}
	w.now = w.now.Add(61 * time.Minute)
	w.sync()
	if n := len(of("planner")); n != 40 {
		t.Errorf("%d questions after it, want 40: 20 of them open", n)
	}
}

// An answer that changes nothing at the agent is said, and handed over again
// after a minute, then after two.
func TestAnAnswerIsHandedOverAgain(t *testing.T) {
	for name, fail := range map[string]error{"taken": nil, "not found": status.Error(codes.NotFound, "no such question")} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.plugin.questions = []*agentprotocolv1.Question{question("task-1:m1", "Ship it?")}
			w.sync()
			w.answer(w.raised()[0].ID, "", "Yes.")
			w.plugin.fail = fail
			var after []int
			for s := range 200 {
				before := w.plugin.calls
				w.sync()
				if w.plugin.calls > before {
					after = append(after, s)
				}
				w.now = w.now.Add(time.Second)
			}
			if !slices.Equal(after, []int{0, 60, 180}) || strings.Count(w.said.String(), "it is handed over again") != 1 || len(w.raised()) != 1 {
				t.Errorf("handed over after %v seconds, said:\n%s", after, w.said.String())
			}
		})
	}
}

// The signed blocker holds the question's id.
func TestTheSignedBlockerHoldsTheQuestionsID(t *testing.T) {
	w := newWorld(t)
	w.plugin.questions = []*agentprotocolv1.Question{question("rotate-token/0a1b", "Ship it?")}
	w.sync()
	b := w.raised()[0]
	if b.Evidence[0].Source != "rotate-token/0a1b" {
		t.Errorf("the evidence = %+v", b.Evidence)
	}
}
