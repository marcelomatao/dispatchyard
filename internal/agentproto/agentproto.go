// Package agentproto speaks for agents that do not speak MCP, through
// agent_protocol plugins that speak the protocol they do, such as A2A: what
// such an agent waits for a person to answer is raised as its blocker, and
// the signed answer is handed back to it.
//
// The log is the only state: the id of a question's session starts with a hash
// of the question, and its blocker names that session, so a broker that takes
// over finds the blocker of a question that is still asked, also once the
// session is forgotten. It hands an answer over again when it cannot tell that
// the agent had it.
package agentproto

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	"github.com/marcelomatao/dispatchyard/internal/mask"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// HeartbeatEvery is how often a question's session heartbeats: the question
// itself says every few seconds that its agent still waits, so the log need
// not. Services.Sessions is made with it.
const HeartbeatEvery = 15 * time.Minute

const (
	// listTimeout bounds a call that asks all of a plugin's agents, and
	// answerTimeout one that answers one of them.
	listTimeout   = 30 * time.Second
	answerTimeout = 10 * time.Second
	// maxQuestionID is the longest id or subject a question may have, in
	// bytes: a blocker's evidence has no longer source.
	maxQuestionID = blocker.MaxSourceLen
	// maxQuestions is how many questions of one agent are looked at; the
	// others wait for their turn.
	maxQuestions = 50
	// maxOpen is how many questions of one agent wait on people at a time:
	// about what one person answers in a sitting, so that the board has room
	// for the other agents.
	maxOpen = 20
	// maxHourly is how many of its questions are raised in an hour: one every
	// two minutes, which an agent that is answered at once can still use.
	maxHourly = 30
	// againAfter is how long an agent has to act on an answer before the
	// broker takes it that it did not get it, twice as long each time.
	againAfter = time.Minute
	// sessionPrefix starts the id of every question's session.
	sessionPrefix = "question-"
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
	refused map[key]bool    // said once
	over    map[string]bool // the agents over a limit, said once
}

// key names a question: what it is about, and a hash of its words, its options,
// its kind and its repository, so that another is never taken for it.
type key struct{ customer, agent, about, words string }

func keyOf(q *agentprotocolv1.Question) key {
	k := key{customer: q.GetCustomer(), agent: q.GetAgent(), about: "subject " + q.GetSubject()}
	if q.GetSubject() == "" {
		k.about = "id " + q.GetId()
	}
	kind, repo := covers(q)
	k.words = hashOf(append([]string{q.GetQuestion(), kind, repo}, q.GetOptions()...)...)
	return k
}

// covers returns the kind and the repository that q's blocker is raised with,
// each empty when q has none that can be.
func covers(q *agentprotocolv1.Question) (kind, repo string) {
	if kind = q.GetKind(); !blocker.ValidKind(kind) {
		kind = ""
	}
	return kind, cut(q.GetRepo(), blocker.MaxRepoLen)
}

func hashOf(parts ...string) string {
	b, err := json.Marshal(parts)
	if err != nil {
		panic("agentproto: marshal strings: " + err.Error()) // strings always marshal
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func (k key) who() string { return k.customer + "/" + k.agent }

// asked is what became of a question that an agent waits on.
type asked struct {
	session string
	beat    time.Time // when to heartbeat the session next
	blocker string    // or "": it is to be raised
	// found is set for a blocker found in the log, until it is seen with no
	// answer; raisedAs is the id its question had then.
	found    bool
	raisedAs string
	// removed says that the blocker's text was removed: raising the question
	// again would write it down anew, so nothing more is done about it.
	removed bool
	// tried is the question's id when its answer was handed over last, and
	// told whether the agent took it. While it still asks, the answer is
	// handed over again at again, and wait later the time after.
	tried string
	told  bool
	again time.Time
	wait  time.Duration
	said  bool // that it is handed over again
}

// New returns the bridge of speaker for customers.
func New(speaker Speaker, customers []eventlog.CustomerID, s Services) *Bridge {
	if s.Clock == nil {
		s.Clock = time.Now
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.DiscardHandler)
	}
	b := &Bridge{speaker: speaker, customers: map[string]bool{}, Services: s, asked: map[key]*asked{}, refused: map[key]bool{}, over: map[string]bool{}}
	for _, c := range customers {
		b.customers[string(c)] = true
	}
	return b
}

// round is what one Sync keeps.
type round struct {
	*Bridge
	logs   map[string][]blocker.Status // by customer, as they were first read
	looked map[string]int              // by agent, as the rest
	open   map[string]int
	hourly map[string]int
	down   map[string]bool // took no answer
	over   map[string]bool // is over a limit
}

// Sync asks the plugin what its agents wait on, raises what is new, and hands
// over the answers there are. A question that fails does not hold the others up:
// the errors come back together, and the next Sync tries again. An agent that
// an answer cannot be handed to is left alone until then.
func (b *Bridge) Sync(ctx context.Context) error {
	lctx, cancel := context.WithTimeout(ctx, listTimeout)
	res, err := b.speaker.Client.ListQuestions(lctx, &agentprotocolv1.ListQuestionsRequest{})
	cancel()
	if err != nil {
		return fmt.Errorf("agentproto: list %s's questions: %w", b.speaker.Name, err)
	}
	away := map[string]bool{}
	for _, who := range res.GetUnreachable() {
		away[who] = true
	}
	r := &round{Bridge: b, logs: map[string][]blocker.Status{}, looked: map[string]int{}, open: map[string]int{},
		hourly: map[string]int{}, down: map[string]bool{}, over: map[string]bool{}}
	var errs []error
	still := map[key]bool{}
	type waiting struct {
		key
		q *agentprotocolv1.Question
	}
	var raise []waiting
	for _, q := range res.GetQuestions() {
		k := keyOf(q)
		if still[k] {
			continue // the same question under two ids
		}
		still[k] = true
		if why := b.refuses(k, q); why != "" {
			if !b.refused[k] {
				b.refused[k] = true
				b.Logger.WarnContext(ctx, "agents: a question was left out", "plugin", b.speaker.Name, "agent", k.who(), "why", why)
			}
			continue
		}
		if r.looked[k.who()]++; r.looked[k.who()] > maxQuestions || r.down[k.who()] {
			continue
		}
		isNew, err := r.follow(ctx, k, q)
		if err != nil {
			errs = append(errs, fmt.Errorf("agentproto: a question of %s: %w", k.who(), err))
		}
		if isNew {
			raise = append(raise, waiting{k, q})
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	// The new ones come last, once it is known how many are open.
	for _, w := range raise {
		if r.down[w.who()] {
			continue // how many it has open was not counted to the end
		}
		if err := r.start(ctx, w.key, w.q); err != nil {
			errs = append(errs, fmt.Errorf("agentproto: a question of %s: %w", w.who(), err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	for who := range r.over {
		if !b.over[who] {
			b.Logger.WarnContext(ctx, "agents: an agent asks more than is raised of one agent; the rest waits",
				"plugin", b.speaker.Name, "agent", who, "open_at_most", maxOpen, "an_hour_at_most", maxHourly)
		}
	}
	b.over = r.over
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
	case q.GetId() == "" || len(q.GetId()) > maxQuestionID || len(q.GetSubject()) > maxQuestionID:
		return "it has no id, or one that is too long"
	case strings.TrimSpace(q.GetQuestion()) == "":
		return "it asks nothing"
	}
	return ""
}

// follow takes one question further, and reports whether it is to be raised:
// one that was not yet, or that is asked again since it was answered.
func (r *round) follow(ctx context.Context, k key, q *agentprotocolv1.Question) (isNew bool, _ error) {
	a := r.asked[k]
	if a == nil {
		var err error
		if a, err = r.find(ctx, k, q); err != nil {
			return false, err
		}
		r.asked[k] = a
	}
	if a.removed {
		return false, nil
	}
	if a.blocker == "" {
		return true, nil
	}
	if err := r.alive(ctx, k, a); err != nil {
		return false, err
	}
	now := r.Clock()
	if a.tried == q.GetId() && now.Before(a.again) {
		return false, nil
	}
	st, err := r.Answers.Wait(ctx, k.caller(), a.blocker, 0)
	if errors.Is(err, sealing.ErrKeyDestroyed) {
		a.removed = true
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Standing != answer.Answered {
		a.found = false
		r.open[k.who()]++
		return false, nil
	}
	switch at := q.GetAskedAt(); {
	case !now.Before(st.Answer.ExpiresAt):
		// The agent was out of reach until it was too late to act on the
		// answer, and still asks: so does the broker.
	case a.told && a.tried != q.GetId():
		// It had its answer, and asks the same again.
	case a.found && a.raisedAs != q.GetId() && (!at.IsValid() || at.AsTime().After(st.Answer.AnsweredAt)):
		// So does this one, as far as a broker can tell that did not hand the
		// answer over itself.
	default:
		return false, r.give(ctx, k, q, a, st)
	}
	*a = asked{session: a.session, beat: a.beat}
	return true, nil
}

// start raises a question as a blocker, unless its agent is over a limit: then
// it waits for a later Sync.
func (r *round) start(ctx context.Context, k key, q *agentprotocolv1.Question) error {
	who := k.who()
	if _, ok := r.hourly[who]; !ok {
		all, err := r.log(ctx, k.customer)
		if err != nil {
			return err
		}
		r.hourly[who] = 0
		for _, st := range all {
			if st.Agent == k.agent && strings.HasPrefix(st.SessionID, sessionPrefix) && r.Clock().Sub(st.RaisedAt) < time.Hour {
				r.hourly[who]++
			}
		}
	}
	if r.open[who] >= maxOpen || r.hourly[who] >= maxHourly {
		r.over[who] = true
		return nil
	}
	a := r.asked[k]
	if err := r.alive(ctx, k, a); err != nil {
		return err
	}
	id, err := r.raise(ctx, k, a.session, q)
	if err != nil {
		return err
	}
	a.blocker = id
	r.open[who]++
	r.hourly[who]++
	return nil
}

// log is what customer's log has of its blockers, in the order they were
// raised.
func (r *round) log(ctx context.Context, customer string) ([]blocker.Status, error) {
	if all, ok := r.logs[customer]; ok {
		return all, nil
	}
	all, err := r.Answers.Blockers(ctx, eventlog.CustomerID(customer))
	if err == nil {
		r.logs[customer] = all
	}
	return all, err
}

func (k key) caller() blocker.Caller {
	return blocker.Caller{Agent: k.agent, Customer: eventlog.CustomerID(k.customer)}
}

// hash names the question k of this plugin's.
func (b *Bridge) hash(k key) string { return hashOf(b.speaker.Name, k.about, k.words) }

// prefix starts the ids of the sessions of the question k, by which its
// blocker is found again.
func (b *Bridge) prefix(k key) string { return sessionPrefix + b.hash(k) + "-" }

// find returns what the log has of the question q: its session, if that is
// still known, and the last blocker that asks what q does.
func (r *round) find(ctx context.Context, k key, q *agentprotocolv1.Question) (*asked, error) {
	a := &asked{}
	if err := r.Sessions.Read(ctx, eventlog.CustomerID(k.customer), func(v *agentsession.View) {
		for _, s := range v.Sessions() { // the latest last
			if s.Agent == k.agent && strings.HasPrefix(s.ID, r.prefix(k)) {
				a.session, a.beat = s.ID, s.LastSeen.Add(s.HeartbeatEvery)
			}
		}
	}); err != nil {
		return nil, err
	}
	all, err := r.log(ctx, k.customer)
	if err != nil {
		return nil, err
	}
	for _, st := range slices.Backward(all) {
		if st.Agent != k.agent || !strings.HasPrefix(st.SessionID, r.prefix(k)) {
			continue
		}
		bl, _, err := r.Answers.Blocker(ctx, eventlog.CustomerID(k.customer), st.ID)
		if errors.Is(err, sealing.ErrKeyDestroyed) {
			a.blocker, a.removed = st.ID, true
			break
		}
		if err != nil {
			return nil, err
		}
		if r.asks(bl, k, q) {
			a.blocker, a.found = bl.ID, true
			if len(bl.Evidence) > 0 {
				a.raisedAs = bl.Evidence[0].Source
			}
			break
		}
	}
	return a, nil
}

// asks reports whether bl is q, as raise records it.
func (b *Bridge) asks(bl blocker.Blocker, k key, q *agentprotocolv1.Question) bool {
	if bl.Question != mask.Mask(cut(q.GetQuestion(), blocker.MaxQuestionLen)) && bl.Question != mask.Mask(b.marked(k, q)) {
		return false
	}
	if kind, repo := covers(q); bl.Kind != mask.Mask(kind) || bl.Repo != mask.Mask(repo) {
		return false
	}
	// Options that could not be raised were left out.
	return bl.Options == nil || slices.EqualFunc(bl.Options, q.GetOptions(), func(was, is string) bool { return was == mask.Mask(is) })
}

// marked is q's question for when the agent has the same open in another task.
func (b *Bridge) marked(k key, q *agentprotocolv1.Question) string {
	mark := " (in another task: " + b.hash(k)[:16] + ")"
	return cut(q.GetQuestion(), blocker.MaxQuestionLen-len(mark)) + mark
}

// alive keeps a's session alive for as long as its question is asked, or
// starts one.
func (b *Bridge) alive(ctx context.Context, k key, a *asked) error {
	if a.session != "" && b.Clock().Before(a.beat) {
		return nil
	}
	who := agentsession.Agent{Customer: eventlog.CustomerID(k.customer), Name: k.agent, Owner: b.speaker.Name}
	var s agentsession.Session
	err := agentsession.ErrNoSession
	if a.session != "" {
		s, err = b.Sessions.Heartbeat(ctx, who, a.session, "waits for an answer")
	}
	if errors.Is(err, agentsession.ErrNoSession) {
		s, err = b.Sessions.RegisterAs(ctx, who, b.prefix(k), b.speaker.Name+" question")
	}
	if err != nil {
		return err
	}
	a.session, a.beat = s.ID, s.LastSeen.Add(s.HeartbeatEvery)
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
	id := q.GetId()
	in := blocker.Input{SessionID: session, Question: cut(q.GetQuestion(), blocker.MaxQuestionLen), Options: q.GetOptions(), Level: level,
		HoldsUp: cut(q.GetHoldsUp(), blocker.MaxHoldsUpLen),
		Evidence: []blocker.EvidenceInput{{SeenAt: now.UTC().Format(time.RFC3339Nano),
			Text:   fmt.Sprintf("%s has waited for this answer%s, as the plugin %s says.", k.agent, since, b.speaker.Name),
			Source: &id}}}
	if in.HoldsUp == "" {
		in.HoldsUp = "the task that " + k.agent + " works on"
	}
	kind, repo := covers(q)
	if kind != "" {
		in.Kind = &kind
	}
	if repo != "" {
		in.Repo = &repo
	}
	caller := k.caller()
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
	in.Question = b.marked(k, q)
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

// give hands the answer that st has to the agent.
func (r *round) give(ctx context.Context, k key, q *agentprotocolv1.Question, a *asked, st answer.State) error {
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
	if a.tried != q.GetId() {
		a.wait = againAfter
	} else if !a.said {
		a.said = true
		r.Logger.WarnContext(ctx, "agents: a question is still asked after its answer was handed over; it is handed over again",
			"plugin", r.speaker.Name, "agent", k.who(), "blocker", a.blocker)
	}
	ctx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	_, err = r.speaker.Client.Answer(ctx, &agentprotocolv1.AnswerRequest{QuestionId: q.GetId(), Customer: k.customer, Agent: k.agent,
		Answer: words, SignedAnswer: signed})
	if code := status.Code(err); code == codes.OK || code == codes.NotFound { // it had it, or waits no longer
		a.tried, a.told = q.GetId(), a.told || code == codes.OK
		a.again, a.wait = r.Clock().Add(a.wait), 2*a.wait
		return nil
	}
	r.down[k.who()] = true
	return fmt.Errorf("hand over the answer to %s: %w", a.blocker, err)
}
