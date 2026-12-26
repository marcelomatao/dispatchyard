// Package agentproto speaks for agents that do not speak MCP, through
// agent_protocol plugins that speak the protocol they do, such as A2A: what
// such an agent waits for a person to answer is raised as its blocker, and
// the signed answer is handed back to it.
//
// The log is the only state: a question's session is named after it, so a
// broker that takes over finds the blocker of a question that is still asked,
// and hands an answer over again when it cannot tell that the agent had it.
package agentproto

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const (
	// callTimeout bounds each call of a plugin: it asks several agents.
	callTimeout = 30 * time.Second
	// maxQuestionID is the longest id a question may have.
	maxQuestionID = 500
	// maxQuestions is how many questions of one plugin are looked at; the
	// others wait for their turn.
	maxQuestions = 500
)

// Speaker is one plugin and the agents it speaks for.
type Speaker struct {
	// Name is the plugin's.
	Name   string
	Client agentprotocolv1.AgentProtocolClient
	// Agents are those that the broker's settings have it speak for, as
	// CUSTOMER/NAME: it speaks for no other, whatever it says.
	Agents map[string]bool
}

// Services are the broker's own, that every agent's calls go through.
type Services struct {
	Sessions *agentsession.Service
	Blockers *blocker.Service
	Answers  *answer.Service
	// Clock gives the time. Nil means time.Now.
	Clock  func() time.Time
	Logger *slog.Logger
}

// Bridge keeps the questions of one Speaker's agents as blockers. It is for
// one goroutine.
type Bridge struct {
	speaker   Speaker
	customers map[string]bool
	Services
	asked   map[key]*asked
	refused map[key]bool // said once
}

// key names a question.
type key struct{ customer, agent, id string }

func (k key) who() string { return k.customer + "/" + k.agent }

// asked is what became of a question that an agent waits on.
type asked struct {
	session, blocker string
	beat             time.Time // when to heartbeat the session next
	given            bool
}

// New returns the bridge of speaker for customers.
func New(speaker Speaker, customers []eventlog.CustomerID, s Services) *Bridge {
	if s.Clock == nil {
		s.Clock = time.Now
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.DiscardHandler)
	}
	b := &Bridge{speaker: speaker, customers: map[string]bool{}, Services: s, asked: map[key]*asked{}, refused: map[key]bool{}}
	for _, c := range customers {
		b.customers[string(c)] = true
	}
	return b
}

// Sync asks the plugin what its agents wait on, raises what is new, and hands
// over the answers there are. A question that fails does not hold the others up:
// the errors come back together, and the next Sync tries again.
func (b *Bridge) Sync(ctx context.Context) error {
	lctx, cancel := context.WithTimeout(ctx, callTimeout)
	res, err := b.speaker.Client.ListQuestions(lctx, &agentprotocolv1.ListQuestionsRequest{})
	cancel()
	if err != nil {
		return fmt.Errorf("agentproto: list %s's questions: %w", b.speaker.Name, err)
	}
	away := map[string]bool{}
	for _, who := range res.GetUnreachable() {
		away[who] = true
	}
	var errs []error
	still := map[key]bool{}
	for i, q := range res.GetQuestions() {
		if i == maxQuestions {
			break
		}
		k := key{q.GetCustomer(), q.GetAgent(), q.GetId()}
		still[k] = true
		if why := b.refuses(k, q); why != "" {
			if !b.refused[k] {
				b.refused[k] = true
				b.Logger.WarnContext(ctx, "agents: a question was left out", "plugin", b.speaker.Name, "agent", k.who(), "why", why)
			}
			continue
		}
		if err := b.sync(ctx, k, q); err != nil {
			errs = append(errs, fmt.Errorf("agentproto: a question of %s: %w", k.who(), err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	for k := range b.asked {
		if !still[k] && !away[k.who()] {
			delete(b.asked, k)
		}
	}
	for k := range b.refused {
		if !still[k] {
			delete(b.refused, k)
		}
	}
	return errors.Join(errs...)
}

// refuses says why q is not raised, or "".
func (b *Bridge) refuses(k key, q *agentprotocolv1.Question) string {
	switch {
	case !b.speaker.Agents[k.who()]:
		return "the broker's settings have the plugin speak for no such agent"
	case !b.customers[k.customer]:
		return "the broker does not serve this customer"
	case k.id == "" || len(k.id) > maxQuestionID:
		return "it has no id, or one that is too long"
	case strings.TrimSpace(q.GetQuestion()) == "":
		return "it asks nothing"
	}
	return ""
}

// sync takes one question further: raised, waited on, answered.
func (b *Bridge) sync(ctx context.Context, k key, q *agentprotocolv1.Question) error {
	who := agentsession.Agent{Customer: eventlog.CustomerID(k.customer), Name: k.agent, Owner: b.speaker.Name}
	a := b.asked[k]
	if a == nil {
		var err error
		if a, err = b.find(ctx, who, k); err != nil {
			return err
		}
	}
	if a == nil || !b.Clock().Before(a.beat) {
		if a == nil {
			a = &asked{}
		}
		if err := b.alive(ctx, who, k, a); err != nil {
			return err
		}
	}
	b.asked[k] = a
	if a.given {
		return nil
	}
	if a.blocker != "" {
		st, err := b.Answers.Wait(ctx, blocker.Caller{Agent: k.agent, Customer: who.Customer}, a.blocker, 0)
		if err != nil || st.Standing != answer.Answered {
			return err
		}
		if b.Clock().Before(st.Answer.ExpiresAt) {
			return b.give(ctx, k, a, st)
		}
		// The agent was out of reach until it was too late to act on the
		// answer, and still asks: so does the broker.
	}
	id, err := b.raise(ctx, k, a.session, q)
	if err != nil {
		return err
	}
	a.blocker = id
	return nil
}

// label names the session of a question, so that its blocker is found again.
func (b *Bridge) label(k key) string {
	sum := sha256.Sum256([]byte(b.speaker.Name + "\x00" + k.id))
	return b.speaker.Name + " question " + hex.EncodeToString(sum[:8])
}

// find returns the session and blocker that the log has for k's question, or nil.
func (b *Bridge) find(ctx context.Context, who agentsession.Agent, k key) (*asked, error) {
	var found *asked
	if err := b.Sessions.Read(ctx, who.Customer, func(v *agentsession.View) {
		for _, s := range v.Sessions() { // the latest last
			if s.Agent == who.Name && s.Label == b.label(k) {
				found = &asked{session: s.ID}
			}
		}
	}); err != nil || found == nil {
		return nil, err
	}
	all, err := b.Answers.Blockers(ctx, who.Customer)
	if err != nil {
		return nil, err
	}
	var latest time.Time
	for _, st := range all {
		if st.SessionID == found.session && st.Agent == who.Name && !st.RaisedAt.Before(latest) {
			found.blocker, latest = st.ID, st.RaisedAt
		}
	}
	return found, nil
}

// alive keeps a's session alive for as long as its question is asked, or
// starts one.
func (b *Bridge) alive(ctx context.Context, who agentsession.Agent, k key, a *asked) error {
	var s agentsession.Session
	err := agentsession.ErrNoSession
	if a.session != "" {
		s, err = b.Sessions.Heartbeat(ctx, who, a.session, "waits for an answer")
	}
	if errors.Is(err, agentsession.ErrNoSession) {
		s, err = b.Sessions.Register(ctx, who, b.label(k))
	}
	if err != nil {
		return err
	}
	a.session, a.beat = s.ID, b.Clock().Add(s.HeartbeatEvery)
	return nil
}

// raise raises q as a blocker of session, and returns its id. What the agent
// got wrong beside the question, such as one option alone, is left out rather
// than the question itself.
func (b *Bridge) raise(ctx context.Context, k key, session string, q *agentprotocolv1.Question) (string, error) {
	now := b.Clock()
	level := q.GetLevel()
	if _, err := blocker.ParseLevel(level); err != nil {
		level = blocker.LevelD.String()
	}
	since := ""
	if q.GetAskedAt().IsValid() {
		since = " since " + q.GetAskedAt().AsTime().UTC().Format("2006-01-02 15:04 UTC")
	}
	in := blocker.Input{SessionID: session, Question: cut(q.GetQuestion(), blocker.MaxQuestionLen), Options: q.GetOptions(), Level: level,
		HoldsUp: cut(q.GetHoldsUp(), blocker.MaxHoldsUpLen),
		Evidence: []blocker.EvidenceInput{{SeenAt: now.UTC().Format(time.RFC3339Nano),
			Text: fmt.Sprintf("%s has waited for this answer%s, as the plugin %s says.", k.agent, since, b.speaker.Name)}}}
	if in.HoldsUp == "" {
		in.HoldsUp = "the task that " + k.agent + " works on"
	}
	if kind := q.GetKind(); blocker.ValidKind(kind) {
		in.Kind = &kind
	}
	if repo := cut(q.GetRepo(), blocker.MaxRepoLen); repo != "" {
		in.Repo = &repo
	}
	caller := blocker.Caller{Agent: k.agent, Customer: eventlog.CustomerID(k.customer)}
	r, err := b.Blockers.Raise(ctx, caller, in)
	if errors.Is(err, blocker.ErrInvalid) && in.Options != nil {
		b.Logger.WarnContext(ctx, "agents: a question's options were left out", "plugin", b.speaker.Name, "agent", k.who(), "err", err)
		in.Options = nil
		r, err = b.Blockers.Raise(ctx, caller, in)
	}
	if err != nil || !r.Duplicate {
		return r.ID, err
	}
	// The broker takes the same words from one agent for one question. In
	// another task they are another: an answer to one is not the other's.
	_, st, err := b.Answers.Blocker(ctx, caller.Customer, r.ID)
	if err != nil || st.SessionID == session {
		return r.ID, err
	}
	mark := " (in another task: " + b.label(k)[len(b.speaker.Name)+1:] + ")"
	in.Question = cut(q.GetQuestion(), blocker.MaxQuestionLen-len(mark)) + mark
	r, err = b.Blockers.Raise(ctx, caller, in)
	return r.ID, err
}

// cut is s, or its start with a mark when it is over most characters.
func cut(s string, most int) string {
	const mark = " […]"
	s = strings.ToValidUTF8(s, "\uFFFD")
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	return string([]rune(s)[:most-utf8.RuneCountInString(mark)]) + mark
}

// give hands the answer that st has to the agent. An agent that no longer
// waits is told nothing.
func (b *Bridge) give(ctx context.Context, k key, a *asked, st answer.State) error {
	// As version 2 of wait_for_answer has it, so one check serves both.
	signed, err := json.Marshal(struct {
		BlockerID string             `json:"blocker_id"`
		State     string             `json:"state"`
		Answer    answer.Wire        `json:"answer"`
		Blocker   answer.BlockerWire `json:"blocker"`
	}{a.blocker, st.Standing.String(), st.Answer.Wire(), answer.BlockerWireOf(st.Blocker)})
	if err != nil {
		return err
	}
	words := st.Answer.Option
	if words == "" {
		words = st.Answer.Text
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err = b.speaker.Client.Answer(ctx, &agentprotocolv1.AnswerRequest{QuestionId: k.id, Customer: k.customer, Agent: k.agent,
		Answer: words, SignedAnswer: signed})
	switch status.Code(err) {
	case codes.OK, codes.NotFound:
		a.given = true
		return nil
	}
	return fmt.Errorf("hand over the answer to %s: %w", a.blocker, err)
}
