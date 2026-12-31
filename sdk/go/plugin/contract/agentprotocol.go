package contract

import (
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
)

// WaitingAgent is an agent, or a fake of one, that speaks the plugin's
// protocol, for its suite. The plugin was granted it as Customer and Name.
type WaitingAgent struct {
	Customer, Name string
	// Ask has the agent wait on a question with those words, in a piece of
	// work of its own.
	Ask func(question string)
	// Got are the answers the agent was given, in words, the first first.
	Got func() []string
}

// AgentProtocol checks the agent protocol's promises against a plugin that
// speaks for a:
//   - ListQuestions gives what the agent waits on, as the agent it was
//     granted, with the same id every time;
//   - Answer hands the answer to the agent once, after which the question is
//     no longer listed and answering it again is NotFound;
//   - an answer to one question leaves the others waiting;
//   - a question or agent it doesn't know is NotFound, and a request that
//     leaves something out is InvalidArgument; the agent is told nothing.
func AgentProtocol(t *testing.T, conn grpc.ClientConnInterface, a WaitingAgent) {
	t.Helper()
	describes(t, conn, "agent_protocol")
	c := agentprotocolv1.NewAgentProtocolClient(conn)
	list := func(want int) []*agentprotocolv1.Question {
		t.Helper()
		r, err := c.ListQuestions(ctx(t), &agentprotocolv1.ListQuestionsRequest{})
		if err != nil || len(r.GetUnreachable()) != 0 || len(r.GetQuestions()) != want {
			t.Fatalf("ListQuestions = %v, %v; want %d questions, and every agent reached", r, err, want)
		}
		return r.GetQuestions()
	}
	list(0)
	a.Ask("First?")
	first := list(1)[0]
	if first.GetId() == "" || len(first.GetId()) > 500 || first.GetCustomer() != a.Customer || first.GetAgent() != a.Name || first.GetQuestion() != "First?" {
		t.Fatalf("the question = %v; want one of %s/%s, with an id of at most 500 characters", first, a.Customer, a.Name)
	}
	a.Ask("Second?")
	second := ""
	for _, q := range list(2) {
		if q.GetId() != first.GetId() {
			second = q.GetId()
		}
	}
	if second == "" {
		t.Fatal("two questions have one id")
	}
	list(2) // and listing them answers nothing

	request := func(edit func(*agentprotocolv1.AnswerRequest)) error {
		r := &agentprotocolv1.AnswerRequest{QuestionId: first.GetId(), Customer: a.Customer, Agent: a.Name, Answer: "yes", SignedAnswer: []byte(`{"answer":{},"blocker":{}}`)}
		edit(r)
		_, err := c.Answer(ctx(t), r)
		return err
	}
	for what, edit := range map[string]func(*agentprotocolv1.AnswerRequest){
		"question":      func(r *agentprotocolv1.AnswerRequest) { r.QuestionId = "" },
		"customer":      func(r *agentprotocolv1.AnswerRequest) { r.Customer = "" },
		"agent":         func(r *agentprotocolv1.AnswerRequest) { r.Agent = "" },
		"answer":        func(r *agentprotocolv1.AnswerRequest) { r.Answer = "" },
		"signed answer": func(r *agentprotocolv1.AnswerRequest) { r.SignedAnswer = nil },
	} {
		refused(t, "Answer with no "+what, request(edit), codes.InvalidArgument)
	}
	refused(t, "Answer to a question nobody asked", request(func(r *agentprotocolv1.AnswerRequest) { r.QuestionId = "no-such-question" }), codes.NotFound)
	refused(t, "Answer to an agent it doesn't speak for", request(func(r *agentprotocolv1.AnswerRequest) { r.Agent = a.Name + "-other" }), codes.NotFound)
	if got := a.Got(); len(got) != 0 {
		t.Fatalf("the agent was told %q before it was answered", got)
	}

	if err := request(func(*agentprotocolv1.AnswerRequest) {}); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	refused(t, "Answer to a question that was answered", request(func(*agentprotocolv1.AnswerRequest) {}), codes.NotFound)
	if got := a.Got(); len(got) != 1 || got[0] != "yes" {
		t.Errorf("the agent was told %q, want yes, once", got)
	}
	if left := list(1)[0]; left.GetId() != second {
		t.Errorf("after the first answer the agent waits on %v, want %s", left, second)
	}
}
