// Package a2a is the agent protocol plugin for agents that speak A2A, the
// Agent2Agent protocol, version 1.0. A task that such an agent has in the
// state input-required waits for a person: its status message is the
// question, and the signed answer goes back as the next message of the task.
package a2a

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed" // the manifest
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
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
	// maxPages, pageSize and maxListed bound what is read of one agent at a
	// time, maxListed in bytes over all its pages.
	maxPages, pageSize, maxListed = 10, 50, 2 << 20
	// maxQuestions is how many questions of one agent are listed; the others
	// wait until these are answered.
	maxQuestions = 50
	// maxAnswered is how many answered questions are remembered of an agent
	// that gives neither an id nor a time to tell the next by.
	maxAnswered = 1000
	// maxResponse is the size of what ListQuestions gives, well under the
	// 4 MiB that gRPC takes.
	maxResponse = 3 << 20
)

// The broker's limits on what is raised, in characters, but for the id's,
// which is in bytes. A test keeps them equal to the broker's own.
const (
	maxID, maxQuestion, maxOption, maxOptions = 500, 2000, 200, 10
	maxHoldsUp, maxKind, maxRepo              = 1000, 64, 256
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
	}
	out.Questions = inTurn(found)
	return out, nil
}

// inTurn has a question of each agent, then the next of each, for as long as
// they fit in one response: what one agent says leaves no other out.
func inTurn(found [][]*agentprotocolv1.Question) []*agentprotocolv1.Question {
	var out []*agentprotocolv1.Question
	room := maxResponse
	for n := range maxQuestions {
		for _, qs := range found {
			if n >= len(qs) {
				continue
			}
			if room -= proto.Size(qs[n]) + 8; room < 0 { // with its tag and length
				return out
			}
			out = append(out, qs[n])
		}
	}
	return out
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
	next, left := "", maxListed
	for range maxPages {
		page, err := a.wire.list(ctx, next, &left)
		if errors.Is(err, errTooLong) && len(out) > 0 {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for _, t := range page.Tasks {
			if t.Status.State != inputRequired || t.ID == "" { // whatever else it lists
				continue
			}
			q := a.question(t)
			if len(q.GetId()) > maxID {
				a.saidID.Do(func() {
					fmt.Fprintf(os.Stderr, "a2a: agent %s/%s has a task whose id is too long; it is not listed\n", a.customer, a.name)
				})
				continue
			}
			if a.answered(q) {
				continue
			}
			if out = append(out, q); len(out) == maxQuestions {
				return out, nil
			}
		}
		if next = page.NextPageToken; next == "" {
			return out, nil
		}
	}
	return out, nil // the rest once these are answered
}

// questionID is the id of a question that task asks with words, those of its
// question and options, in message: a message's id, or a time. Without
// message it is the question's subject. docs/a2a.md gives it to agents.
func questionID(task, message string, words []string) string {
	h := sha256.New()
	for _, w := range append([]string{message}, words...) {
		_, _ = h.Write(append([]byte(w), 0)) // which never fails
	}
	return url.QueryEscape(task) + "/" + hex.EncodeToString(h.Sum(nil)) // which leaves the task's id no slash
}

// question is what t waits on.
func (a *agent) question(t task) *agentprotocolv1.Question {
	q := &agentprotocolv1.Question{Customer: a.customer, Agent: a.name}
	if at, err := time.Parse(time.RFC3339Nano, t.Status.Timestamp); err == nil {
		q.AskedAt = timestamppb.New(at)
	}
	var texts []string
	message := t.Status.Timestamp
	if m := t.Status.Message; m != nil {
		message = cmp.Or(m.MessageID, message)
		for _, p := range m.Parts {
			switch {
			case p.Text != "":
				texts = append(texts, p.Text)
			case p.MediaType == QuestionType:
				var more struct {
					Options []string `json:"options"`
					HoldsUp string   `json:"holds_up"`
					Level   string   `json:"level"`
					Kind    string   `json:"kind"`
					Repo    string   `json:"repo"`
				}
				if json.Unmarshal(p.Data, &more) == nil { // else the words alone
					q.Options, q.HoldsUp, q.Level = more.Options, cut(more.HoldsUp, maxHoldsUp), cut(more.Level, maxKind)
					q.Kind, q.Repo = cut(more.Kind, maxKind), cut(more.Repo, maxRepo)
				}
			}
		}
	}
	text := strings.TrimSpace(strings.Join(texts, "\n"))
	words := append([]string{text}, q.GetOptions()...) // before they are cut
	q.Id, q.Subject = questionID(t.ID, message, words), questionID(t.ID, "", words)
	if q.Question = cut(text, maxQuestion); text == "" {
		q.Question = cut("The agent waits for input on its task "+t.ID+", and did not say what it needs.", maxQuestion)
	}
	// One over the limit is kept, by which the broker sees that there are too
	// many and leaves them all out.
	q.Options = q.GetOptions()[:min(len(q.GetOptions()), maxOptions+1)]
	for i, o := range q.GetOptions() {
		q.Options[i] = cut(o, maxOption)
	}
	return q
}

// cut is s, or its start with a mark when it is over most characters.
func cut(s string, most int) string {
	const mark = " […]"
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	return string([]rune(s)[:most-utf8.RuneCountInString(mark)]) + mark
}

// answer hands r to the task that asked.
func (a *agent) answer(ctx context.Context, r *agentprotocolv1.AnswerRequest) error {
	escaped, _, ok := strings.Cut(r.GetQuestionId(), "/")
	id, err := url.QueryUnescape(escaped)
	if !ok || err != nil || id == "" {
		return errNoTask
	}
	t, err := a.waiting(ctx, id, r.GetQuestionId())
	if err != nil {
		return err
	}
	err = a.wire.send(ctx, message{
		// The same however often it is sent, so an agent can tell.
		MessageID: "dispatchyard-answer:" + r.GetQuestionId(), TaskID: t.ID, ContextID: t.ContextID, Role: "ROLE_USER",
		Parts: []part{{Text: r.GetAnswer()}, {Data: r.GetSignedAnswer(), MediaType: AnswerType}},
	})
	if errors.Is(err, errNoTask) { // it moved on meanwhile, or takes no message there
		if _, err = a.waiting(ctx, id, r.GetQuestionId()); err == nil {
			err = errors.New("a2a: the agent did not find the task that it says still waits")
		}
	}
	if err == nil {
		a.remember(a.question(t))
	}
	return err
}

// waiting is the agent's task id if it waits on question, else errNoTask.
func (a *agent) waiting(ctx context.Context, id, question string) (task, error) {
	t, err := a.wire.get(ctx, id)
	if err == nil && (t.Status.State != inputRequired || a.question(t).GetId() != question) {
		err = errNoTask
	}
	return t, err
}

// remember keeps that q was answered, if nothing but its words tells it from
// the next question of its task: asked again, it is not listed.
func (a *agent) remember(q *agentprotocolv1.Question) {
	if q.GetId() != q.GetSubject() || a.answered(q) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.had = append(a.had, q.GetId())
	a.had = a.had[max(0, len(a.had)-maxAnswered):]
}

func (a *agent) answered(q *agentprotocolv1.Question) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.had, q.GetId())
}
