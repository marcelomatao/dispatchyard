package a2a

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a/fakes"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

func text(s string) map[string]any { return map[string]any{"text": s} }

// serving configures a server for one agent of acme, planner, at h.
func serving(t *testing.T, scheme, token string, h http.Handler) *server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	g := plugin.Grants{"agents": "acme/planner=" + scheme + srv.URL + "/"}
	if token != "" {
		g["tokens"] = "acme/planner=" + token + "\n"
	}
	s := &server{}
	if err := s.configure(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *server) asked(t *testing.T) *agentprotocolv1.ListQuestionsResponse {
	t.Helper()
	res, err := s.ListQuestions(t.Context(), &agentprotocolv1.ListQuestionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func answerTo(q *agentprotocolv1.Question) *agentprotocolv1.AnswerRequest {
	return &agentprotocolv1.AnswerRequest{QuestionId: q.GetId(), Customer: q.GetCustomer(), Agent: q.GetAgent(), Answer: "eu", SignedAnswer: []byte(`{"answer":{}}`)}
}

// Over both bindings: a waiting task is a question with all it says, and its
// answer is the next message of that task.
func TestAWaitingTaskIsAQuestion(t *testing.T) {
	for binding, scheme := range map[string]string{"HTTP+JSON": "", "JSON-RPC": "jsonrpc+"} {
		t.Run(binding, func(t *testing.T) {
			a := &fakes.Agent{Token: "tok-1"}
			s := serving(t, scheme, "tok-1", a)
			if res := s.asked(t); len(res.GetQuestions())+len(res.GetUnreachable()) != 0 {
				t.Fatalf("an agent with no tasks: %v", res)
			}
			id := a.Ask(text("Which region?"), text("Both have room."), map[string]any{"mediaType": QuestionType,
				"data": map[string]any{"options": []string{"eu", "us"}, "holds_up": "the rollout", "level": "C", "kind": "pick-region", "repo": "acme/shop"}})
			qs := s.asked(t).GetQuestions()
			if len(qs) != 1 {
				t.Fatalf("questions = %v", qs)
			}
			q := qs[0]
			if q.GetQuestion() != "Which region?\nBoth have room." || strings.Join(q.GetOptions(), " ") != "eu us" || q.GetHoldsUp() != "the rollout" ||
				q.GetLevel() != "C" || q.GetKind() != "pick-region" || q.GetRepo() != "acme/shop" || q.GetCustomer() != "acme" || q.GetAgent() != "planner" || !q.GetAskedAt().IsValid() {
				t.Errorf("the question = %v", q)
			}
			if again := s.asked(t).GetQuestions(); len(again) != 1 || again[0].GetId() != q.GetId() {
				t.Errorf("asked again it is %v, want id %s", again, q.GetId())
			}
			if _, err := s.Answer(t.Context(), answerTo(q)); err != nil {
				t.Fatal(err)
			}
			sent := a.Sent()
			if len(sent) != 1 || sent[0].TaskID != id || sent[0].Text != "eu" || sent[0].DataType != AnswerType || string(sent[0].Data) != `{"answer":{}}` {
				t.Errorf("the agent got %+v", sent)
			}
			if _, err := s.Answer(t.Context(), answerTo(q)); status.Code(err) != codes.NotFound || len(a.Sent()) != 1 {
				t.Errorf("answered twice: %v", err)
			}
		})
	}
}

// The next question of a task is another, and an answer to the one before
// does not answer it.
func TestAnAnswerIsForOneQuestion(t *testing.T) {
	a := &fakes.Agent{}
	s := serving(t, "", "", a)
	id := a.Ask(text("Delete the old index?"))
	first := s.asked(t).GetQuestions()[0]
	a.AskAgain(id, text("Delete the whole database?"))
	second := s.asked(t).GetQuestions()[0]
	if first.GetId() == second.GetId() {
		t.Fatal("two questions of one task have one id")
	}
	if _, err := s.Answer(t.Context(), answerTo(first)); status.Code(err) != codes.NotFound {
		t.Errorf("an answer to the question before: %v", err)
	}
	a.Cancel(id)
	if _, err := s.Answer(t.Context(), answerTo(second)); status.Code(err) != codes.NotFound {
		t.Errorf("an answer to a canceled task: %v", err)
	}
	if got := s.asked(t).GetQuestions(); len(got) != 0 || len(a.Sent()) != 0 {
		t.Errorf("questions %v, sent %v", got, a.Sent())
	}
}

// A task that waits without a word still shows, and one page is not all.
func TestEveryWaitingTaskShows(t *testing.T) {
	a := &fakes.Agent{}
	s := serving(t, "", "", a)
	a.Ask()
	for range 120 {
		a.Ask(text("More?"))
	}
	qs := s.asked(t).GetQuestions()
	if len(qs) != 121 || !strings.Contains(qs[0].GetQuestion(), "did not say what it needs") {
		t.Errorf("%d questions, the first %v", len(qs), qs[0])
	}
	if _, err := s.Answer(t.Context(), answerTo(qs[0])); err != nil {
		t.Errorf("answer a task that said nothing: %v", err)
	}
}

// An agent that refuses, answers something else or redirects is out of reach,
// and what it said is in no error.
func TestAnAgentOutOfReach(t *testing.T) {
	down := &fakes.Agent{}
	down.Ask(text("Ship it?"))
	q := serving(t, "", "", down).asked(t).GetQuestions()[0]
	down.Down(true)
	locked := &fakes.Agent{Token: "another"}
	stolen := ""
	thief := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { stolen = r.Header.Get("Authorization") }))
	defer thief.Close()
	for name, h := range map[string]http.Handler{"down": down, "refuses the token": locked,
		"speaks something else": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>top-secret</html>")) }),
		"redirects":             http.RedirectHandler(thief.URL, http.StatusTemporaryRedirect),
	} {
		for _, scheme := range []string{"", "jsonrpc+"} {
			s := serving(t, scheme, "tok-1", h)
			if res := s.asked(t); len(res.GetUnreachable()) != 1 || res.GetUnreachable()[0] != "acme/planner" {
				t.Errorf("%s%s: %v", scheme, name, res)
			}
			_, err := s.Answer(t.Context(), answerTo(q))
			if status.Code(err) != codes.Unavailable || strings.Contains(err.Error(), "top-secret") || strings.Contains(err.Error(), "tok-1") {
				t.Errorf("%s%s: answer: %v", scheme, name, err)
			}
		}
	}
	if stolen != "" {
		t.Error("a redirect took the token along")
	}
}

func TestGrants(t *testing.T) {
	if _, err := plugins.ParseManifest(Manifest); err != nil {
		t.Error(err)
	}
	for _, good := range []plugin.Grants{
		{"agents": "acme/planner=https://a.example.com/a2a acme/writer=jsonrpc+https://b.example.com", "tokens": "acme/planner=a=b"},
		{"agents": "acme/planner=http://127.0.0.1:9000"},
	} {
		if err := (&server{}).configure(t.Context(), good); err != nil {
			t.Errorf("%v: %v", good["agents"], err)
		}
	}
	for _, bad := range []plugin.Grants{
		{}, {"agents": "planner=https://a.example.com"}, {"agents": "acme/planner"}, {"agents": "acme/planner=http://a.example.com"},
		{"agents": "acme/planner=https://u:hidden@a.example.com"}, {"agents": "acme/planner=https://a.example.com?key=hidden"},
		{"agents": "acme/planner=https://a.example.com acme/planner=https://b.example.com"},
		{"agents": "acme/planner=https://a.example.com", "tokens": "hidden"},
		{"agents": "acme/planner=https://a.example.com", "tokens": "acme/other=hidden"},
		{"agents": "acme/planner=https://a.example.com", "tokens": "acme/planner=hidden acme/planner=hidden"},
	} {
		if err := (&server{}).configure(t.Context(), bad); err == nil || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%v: %v", bad["agents"], err)
		}
	}
}
