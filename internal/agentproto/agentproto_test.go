package agentproto

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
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
	fail      error
	given     []*agentprotocolv1.AnswerRequest
}

func (p *plugin) ListQuestions(context.Context, *agentprotocolv1.ListQuestionsRequest, ...grpc.CallOption) (*agentprotocolv1.ListQuestionsResponse, error) {
	return &agentprotocolv1.ListQuestionsResponse{Questions: p.questions, Unreachable: p.away}, nil
}

func (p *plugin) Answer(_ context.Context, r *agentprotocolv1.AnswerRequest, _ ...grpc.CallOption) (*agentprotocolv1.AnswerResponse, error) {
	if p.fail != nil {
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
	w.Bridge = New(Speaker{Name: "a2a", Client: w.plugin, Agents: map[string]bool{"acme/planner": true, "globex/planner": true}},
		[]eventlog.CustomerID{"acme"}, Services{Clock: clock, Logger: slog.New(slog.NewTextHandler(&w.said, nil)),
			Sessions: agentsession.New(w.store, agentsession.Options{Clock: clock}),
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
	for range 10 {
		w.now = w.now.Add(20 * time.Second)
		w.sync()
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
