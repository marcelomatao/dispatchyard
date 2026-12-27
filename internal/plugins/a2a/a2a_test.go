package a2a

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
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

// A task that waits without a word still shows.
func TestEveryWaitingTaskShows(t *testing.T) {
	a := &fakes.Agent{}
	s := serving(t, "", "", a)
	a.Ask()
	for range 9 {
		a.Ask(text("More?"))
	}
	qs := s.asked(t).GetQuestions()
	if len(qs) != 10 || !strings.Contains(qs[0].GetQuestion(), "did not say what it needs") {
		t.Errorf("%d questions, the first %v", len(qs), qs[0])
	}
	if _, err := s.Answer(t.Context(), answerTo(qs[0])); err != nil {
		t.Errorf("answer a task that said nothing: %v", err)
	}
}

// Other words or options are another question, also in the same message of the
// same task, and an answer to the ones before is not theirs. The same words
// said once more have another id and the same subject.
func TestAQuestionsIdHoldsItsWords(t *testing.T) {
	guide, err := os.ReadFile("../../../docs/a2a.md") // whose example is this one
	if got := questionID("task-1", "m-1", []string{"Which region?", "eu", "us"}); err != nil || !strings.Contains(string(guide), "\n`"+got+"`.") {
		t.Errorf("docs/a2a.md does not have the example's id %s, %v", got, err)
	}
	a := &fakes.Agent{}
	s := serving(t, "", "", a)
	options := func(o ...string) map[string]any {
		return map[string]any{"mediaType": QuestionType, "data": map[string]any{"options": o}}
	}
	id := a.Ask(text("Delete the old index?"), options("yes", "no"))
	first := s.asked(t).GetQuestions()[0]
	if want := questionID(id, "m-1", []string{"Delete the old index?", "yes", "no"}); first.GetId() != want {
		t.Errorf("the id = %s, want %s as docs/a2a.md has it", first.GetId(), want)
	}
	for _, parts := range [][]map[string]any{{text("Delete the whole database?"), options("yes", "no")}, {text("Delete the old index?"), options("no", "maybe")}} {
		a.Reword(id, parts...)
		if q := s.asked(t).GetQuestions()[0]; q.GetId() == first.GetId() || q.GetSubject() == first.GetSubject() {
			t.Errorf("other words, one question: %v and %v", first, q)
		}
		if _, err := s.Answer(t.Context(), answerTo(first)); status.Code(err) != codes.NotFound || len(a.Sent()) != 0 {
			t.Errorf("an answer to other words: %v", err)
		}
	}
	a.AskAgain(id, text("Delete the old index?"), options("yes", "no"))
	if q := s.asked(t).GetQuestions()[0]; q.GetId() == first.GetId() || q.GetSubject() != first.GetSubject() {
		t.Errorf("the same words once more: %v, then %v", first, q)
	}
}

// Without an id and a time, the same words of one task are one question: once
// it had its answer it is not listed again, and other words are.
func TestAnAgentThatGivesNeitherIdNorTime(t *testing.T) {
	a := &fakes.Agent{Bare: true}
	s := serving(t, "", "", a)
	id := a.Ask(text("Ship it?"))
	q := s.asked(t).GetQuestions()[0]
	if again := s.asked(t).GetQuestions(); len(again) != 1 || q.GetAskedAt() != nil {
		t.Errorf("before its answer: %v", again)
	}
	if _, err := s.Answer(t.Context(), answerTo(q)); err != nil {
		t.Fatal(err)
	}
	a.AskAgain(id, text("Ship it?"))
	if again := s.asked(t).GetQuestions(); len(again) != 0 {
		t.Errorf("answered, and listed again: %v", again)
	}
	a.AskAgain(id, text("Ship the other one?"))
	if other := s.asked(t).GetQuestions(); len(other) != 1 {
		t.Errorf("other words: %v", other)
	}
}

// An agent that finds no task for the answer, while the task still waits, did
// not have it: that is not the end of the question.
func TestAnAgentThatDoesNotFindItsOwnTask(t *testing.T) {
	for _, scheme := range []string{"", "jsonrpc+"} {
		a := &fakes.Agent{Deaf: true}
		s := serving(t, scheme, "", a)
		a.Ask(text("Ship it?"))
		if _, err := s.Answer(t.Context(), answerTo(s.asked(t).GetQuestions()[0])); status.Code(err) != codes.Unavailable {
			t.Errorf("%q: the answer: %v, want Unavailable", scheme, err)
		}
	}
	// One whose task was canceled between the two is not asked again.
	a := &fakes.Agent{Deaf: true}
	id := ""
	s := serving(t, "", "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.ServeHTTP(w, r)
		if r.Method == http.MethodPost {
			a.Cancel(id)
		}
	}))
	id = a.Ask(text("Ship it?"))
	if _, err := s.Answer(t.Context(), answerTo(s.asked(t).GetQuestions()[0])); status.Code(err) != codes.NotFound {
		t.Errorf("the answer to a task canceled meanwhile: %v, want NotFound", err)
	}
}

// What one agent says is cut to what the broker takes, and however much it
// says, the other agent's question comes back in the same response.
func TestOneAgentLeavesRoomForTheOther(t *testing.T) {
	loud, quiet := &fakes.Agent{}, &fakes.Agent{}
	long := strings.Repeat("é", 5000)
	for range 60 {
		loud.Ask(text(long), map[string]any{"mediaType": QuestionType, "data": map[string]any{"options": slices.Repeat([]string{long}, 12),
			"holds_up": long, "level": long, "kind": long, "repo": long}})
	}
	quiet.Ask(text("Ship it?"))
	s := &server{}
	first, second := httptest.NewServer(loud), httptest.NewServer(quiet)
	defer first.Close()
	defer second.Close()
	for name, tc := range map[string]struct {
		body string // of the loud agent, in place of its tasks
		want int    // of its questions
	}{
		"many questions, each long": {"", 10}, // two pages: with a third over 2 MiB are read
		"one reply too long":        {`{"tasks":[]` + strings.Repeat(" ", maxListed) + `}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			first.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.body != "" {
					_, _ = w.Write([]byte(tc.body))
					return
				}
				q := r.URL.Query()
				q.Set("pageSize", "5")
				r.URL.RawQuery = q.Encode()
				loud.ServeHTTP(w, r)
			})
			if err := s.configure(t.Context(), plugin.Grants{"agents": "acme/loud=" + first.URL + " acme/quiet=" + second.URL}); err != nil {
				t.Fatal(err)
			}
			res, of := s.asked(t), map[string]int{}
			for _, q := range res.GetQuestions() {
				of[q.GetAgent()]++
				if q.GetAgent() == "loud" && (utf8.RuneCountInString(q.GetQuestion()) != maxQuestion || len(q.GetOptions()) != maxOptions+1 ||
					utf8.RuneCountInString(q.GetOptions()[10]) != maxOption || utf8.RuneCountInString(q.GetHoldsUp()) != maxHoldsUp ||
					utf8.RuneCountInString(q.GetKind()) != maxKind || utf8.RuneCountInString(q.GetRepo()) != maxRepo) {
					t.Fatalf("not cut: %v", q)
				}
			}
			if of["quiet"] != 1 || of["loud"] != tc.want || len(res.GetUnreachable()) != min(1, len(tc.body)) {
				t.Errorf("questions of each = %v, unreachable %v; want %d of loud and one of quiet", of, res.GetUnreachable(), tc.want)
			}
		})
	}
}

// Questions are taken from each agent in turn, for as long as they fit.
func TestAResponseHasRoomForEveryAgent(t *testing.T) {
	big := &agentprotocolv1.Question{Agent: "big", Question: strings.Repeat("x", 100<<10)}
	small := &agentprotocolv1.Question{Agent: "small", Question: "Ship it?"}
	res := &agentprotocolv1.ListQuestionsResponse{Questions: inTurn([][]*agentprotocolv1.Question{slices.Repeat([]*agentprotocolv1.Question{big}, 50), {small}})}
	if n := proto.Size(res); n > maxResponse || n < maxResponse-(200<<10) || res.GetQuestions()[1] != small {
		t.Errorf("%d questions in %d bytes, the second of %s", len(res.GetQuestions()), n, res.GetQuestions()[1].GetAgent())
	}
}

// At most 50 questions of an agent are listed, and none with an id that is
// too long.
func TestWhatIsListedOfAnAgentIsLimited(t *testing.T) {
	a := &fakes.Agent{}
	s := serving(t, "", "", a)
	for range 60 {
		a.Ask(text("More?"))
	}
	if n := len(s.asked(t).GetQuestions()); n != maxQuestions {
		t.Errorf("%d questions, want %d", n, maxQuestions)
	}
	s = serving(t, "", "", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"tasks":[{"id":%q,"status":{"state":%q}},{"id":"t2","status":{"state":%q}}]}`, strings.Repeat("t", maxID), inputRequired, inputRequired)
	}))
	if qs := s.asked(t).GetQuestions(); len(qs) != 1 || !strings.HasPrefix(qs[0].GetId(), "t2/") {
		t.Errorf("listed %v, want t2's alone", qs)
	}
}

// The plugin cuts to the broker's own limits.
func TestTheLimitsAreTheBrokers(t *testing.T) {
	got := []int{maxQuestion, maxOption, maxOptions, maxHoldsUp, maxKind, maxRepo, maxID}
	want := []int{blocker.MaxQuestionLen, blocker.MaxOptionLen, blocker.MaxOptions, blocker.MaxHoldsUpLen, blocker.MaxKindLen, blocker.MaxRepoLen, blocker.MaxSourceLen}
	if !slices.Equal(got, want) {
		t.Errorf("limits %v, want %v", got, want)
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
		{"agents": "acme/planner=https://a.example.com", "tokens": "acme/planner=t part/hidden="},
		{"agents": "acme/planner=https://a.example.com", "tokens": "part/hidden=t"},
		{"agents": "acme/planner=https://a.example.com", "tokens": "acme/planner=hidden acme/planner=hidden"},
	} {
		if err := (&server{}).configure(t.Context(), bad); err == nil || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%v: %v", bad["agents"], err)
		}
	}
}

// An error of the call itself says one of a few fixed things, and nothing of
// what the agent sent or of where it is.
func TestATransportErrorIsOneOfAFewWords(t *testing.T) {
	raw := func(reply string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(reply))
			_ = c.Close()
		}
	}
	plain := httptest.NewServer(raw(""))
	defer plain.Close()
	unknown := httptest.NewUnstartedServer(raw(""))
	unknown.Config.ErrorLog = log.New(io.Discard, "", 0)
	unknown.StartTLS()
	defer unknown.Close()
	noise := httptest.NewServer(raw("top-secret noise\r\n\r\n"))
	defer noise.Close()
	header := httptest.NewServer(raw("HTTP/1.1 200 OK\r\ntop-secret\r\n\r\n"))
	defer header.Close()
	gone := httptest.NewServer(raw(""))
	gone.Close()
	hangs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hangs.Close()
	for name, tc := range map[string]struct{ base, want string }{
		"nothing sent":   {plain.URL, "its answer was broken"},
		"not HTTP":       {noise.URL, "its answer was broken"},
		"a broken head":  {header.URL, "its answer was broken"},
		"nobody there":   {gone.URL, "the connection was refused"},
		"unknown issuer": {unknown.URL, "no TLS connection that can be trusted"},
		"plain HTTP":     {"https://" + strings.TrimPrefix(noise.URL, "http://"), "no TLS connection that can be trusted"},
		"hangs":          {hangs.URL, "timed out"},
		"no such scheme": {"other://top-secret", "the call failed"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := (&transport{client: &http.Client{}, base: tc.base}).do(ctx, http.MethodGet, "/tasks?top-secret", restType, nil, nil, nil)
			if err == nil || err.Error() != "a2a: the agent did not answer: "+tc.want {
				t.Errorf("got %v, want: %s", err, tc.want)
			}
		})
	}
}
