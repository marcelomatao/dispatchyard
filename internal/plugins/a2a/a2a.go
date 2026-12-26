// Package a2a is the agent protocol plugin for agents that speak A2A, the
// Agent2Agent protocol, version 1.0. A task that such an agent has in the
// state input-required waits for a person: its status message is the
// question, and the signed answer goes back as the next message of the task.
package a2a

import (
	"context"
	_ "embed" // the manifest
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

// Manifest is the plugin's manifest, which its publisher signs with its
// program and ships beside it as PROGRAM.manifest.json.
//
//go:embed manifest.json
var Manifest []byte

const (
	// QuestionType is the media type of a data part that says more about a
	// question than its words: "options", "holds_up", "level", "kind", "repo".
	QuestionType = "application/vnd.dispatchyard.question+json"
	// AnswerType is the media type of the data part that holds a signed answer
	// and the blocker it answers.
	AnswerType = "application/vnd.dispatchyard.signed-answer+json"

	// askTimeout bounds one agent's part of ListQuestions, so that one that
	// hangs does not hold up the others.
	askTimeout = 10 * time.Second
	// maxPages and pageSize bound what is read of one agent at a time.
	maxPages, pageSize = 10, 50
)

// Plugin is the plugin's program.
func Plugin() plugin.Plugin {
	s := &server{}
	return plugin.Plugin{Manifest: Manifest, Configure: s.configure,
		Register: func(r grpc.ServiceRegistrar) { agentprotocolv1.RegisterAgentProtocolServer(r, s) }}
}

// server serves the AgentProtocol service. Its agents are set once, by
// configure, before any other call.
type server struct {
	agentprotocolv1.UnimplementedAgentProtocolServer
	agents []*agent
}

func (s *server) configure(_ context.Context, g plugin.Grants) error {
	agents, err := parseAgents(g["agents"], g["tokens"], &http.Client{
		// A redirect would take the token, or the answer, to another place.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	if err != nil {
		return err
	}
	s.agents = agents
	return nil
}

// ListQuestions asks every agent at once for the tasks that wait for input.
func (s *server) ListQuestions(ctx context.Context, _ *agentprotocolv1.ListQuestionsRequest) (*agentprotocolv1.ListQuestionsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	found := make([][]*agentprotocolv1.Question, len(s.agents))
	failed := make([]error, len(s.agents))
	var wg sync.WaitGroup
	for i, a := range s.agents {
		wg.Go(func() { found[i], failed[i] = a.questions(ctx) })
	}
	wg.Wait()
	out := &agentprotocolv1.ListQuestionsResponse{}
	for i, a := range s.agents {
		if failed[i] != nil {
			a.say(failed[i])
			out.Unreachable = append(out.Unreachable, a.customer+"/"+a.name)
			continue
		}
		a.say(nil)
		out.Questions = append(out.Questions, found[i]...)
	}
	return out, nil
}

// Answer sends the answer as the next message of the question's task, if the
// task still waits on that question.
func (s *server) Answer(ctx context.Context, r *agentprotocolv1.AnswerRequest) (*agentprotocolv1.AnswerResponse, error) {
	if r.GetQuestionId() == "" || r.GetCustomer() == "" || r.GetAgent() == "" || r.GetAnswer() == "" || !json.Valid(r.GetSignedAnswer()) {
		return nil, status.Error(codes.InvalidArgument, "a2a: an answer names its question, customer and agent, and holds the answer in words and signed")
	}
	i := slices.IndexFunc(s.agents, func(a *agent) bool { return a.customer == r.GetCustomer() && a.name == r.GetAgent() })
	if i < 0 {
		return nil, status.Errorf(codes.NotFound, "a2a: no agent %s/%s was granted", r.GetCustomer(), r.GetAgent())
	}
	err := s.agents[i].answer(ctx, r)
	switch {
	case errors.Is(err, errNoTask):
		return nil, status.Error(codes.NotFound, "a2a: the agent no longer waits on this question")
	case err != nil:
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return &agentprotocolv1.AnswerResponse{}, nil
}

// questions are those that the agent's tasks wait on.
func (a *agent) questions(ctx context.Context) ([]*agentprotocolv1.Question, error) {
	var out []*agentprotocolv1.Question
	next := ""
	for range maxPages {
		page, err := a.wire.list(ctx, next)
		if err != nil {
			return nil, err
		}
		for _, t := range page.Tasks {
			if t.Status.State == inputRequired && t.ID != "" { // whatever else it lists
				out = append(out, a.question(t))
			}
		}
		if next = page.NextPageToken; next == "" {
			return out, nil
		}
	}
	return out, nil // the rest once these are answered
}

// questionID is the id of what t waits on: another for each time it asks.
func questionID(t task) string {
	id := url.QueryEscape(t.ID) + ":" // which leaves the task's id no colon
	if m := t.Status.Message; m != nil && m.MessageID != "" {
		return id + m.MessageID
	}
	return id + t.Status.Timestamp
}

// question is what t waits on.
func (a *agent) question(t task) *agentprotocolv1.Question {
	q := &agentprotocolv1.Question{Id: questionID(t), Customer: a.customer, Agent: a.name}
	if at, err := time.Parse(time.RFC3339Nano, t.Status.Timestamp); err == nil {
		q.AskedAt = timestamppb.New(at)
	}
	var words []string
	if t.Status.Message != nil {
		for _, p := range t.Status.Message.Parts {
			switch {
			case p.Text != "":
				words = append(words, p.Text)
			case p.MediaType == QuestionType:
				var more struct {
					Options []string `json:"options"`
					HoldsUp string   `json:"holds_up"`
					Level   string   `json:"level"`
					Kind    string   `json:"kind"`
					Repo    string   `json:"repo"`
				}
				if json.Unmarshal(p.Data, &more) == nil { // else the words alone
					q.Options, q.HoldsUp, q.Level, q.Kind, q.Repo = more.Options, more.HoldsUp, more.Level, more.Kind, more.Repo
				}
			}
		}
	}
	if q.Question = strings.TrimSpace(strings.Join(words, "\n")); q.Question == "" {
		q.Question = "The agent waits for input on its task " + t.ID + ", and did not say what it needs."
	}
	return q
}

// answer hands r to the task that asked.
func (a *agent) answer(ctx context.Context, r *agentprotocolv1.AnswerRequest) error {
	escaped, _, ok := strings.Cut(r.GetQuestionId(), ":")
	id, err := url.QueryUnescape(escaped)
	if !ok || err != nil || id == "" {
		return errNoTask
	}
	t, err := a.wire.get(ctx, id)
	if err != nil {
		return err
	}
	if t.Status.State != inputRequired || questionID(t) != r.GetQuestionId() {
		return errNoTask
	}
	return a.wire.send(ctx, message{
		// The same however often it is sent, so an agent can tell.
		MessageID: "dispatchyard-answer:" + r.GetQuestionId(), TaskID: t.ID, ContextID: t.ContextID, Role: "ROLE_USER",
		Parts: []part{{Text: r.GetAnswer()}, {Data: r.GetSignedAnswer(), MediaType: AnswerType}},
	})
}
