package judgment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var start = time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

const acme eventlog.CustomerID = "acme"

// models is a model-account plugin whose model is complete.
type models struct {
	modelaccountv1.ModelAccountClient
	complete func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error)
	asked    []*modelaccountv1.CompleteRequest
}

func (m *models) Complete(_ context.Context, r *modelaccountv1.CompleteRequest, _ ...grpc.CallOption) (*modelaccountv1.CompleteResponse, error) {
	m.asked = append(m.asked, r)
	return m.complete(r)
}

func says(text string) func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
	return func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
		return &modelaccountv1.CompleteResponse{Outcome: modelaccountv1.CompleteResponse_OUTCOME_DONE, Text: text, InputTokens: 100, OutputTokens: 10}, nil
	}
}

// first is a model sure of the first option of every question.
func first(r *modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
	var in struct{ Questions []agent.Question }
	_, body, _ := strings.Cut(r.GetInput(), "\n")
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		return nil, err
	}
	var out []string
	for _, q := range in.Questions {
		out = append(out, fmt.Sprintf(`{"n":%d,"option":1,"sure":true,"reason":"Routine."}`, q.N))
	}
	return says(`{"answers":[` + strings.Join(out, ",") + `]}`)(r)
}

// within runs run as the judgment agent, in this process. The two talk over
// the system's pipes, as with a process, so either may write before the
// other reads.
func within(run func(io.Reader, io.Writer) error) Runner {
	return func(_ context.Context, talk func(io.Writer, io.Reader) error) error {
		inR, inW, err := os.Pipe()
		if err != nil {
			return err
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			return errors.Join(err, inR.Close(), inW.Close())
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = run(inR, outW)
			_, _ = inR.Close(), outW.Close()
		}()
		err = talk(inW, outR)
		_, _ = inW.Close(), outR.Close()
		<-done
		return err
	}
}

// The agent of the tests judges a digest of any length, and one that reads
// nothing holds nobody up.
func TestWithin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for n := range 1200 {
			s := session{judge: &Judge{models: &models{complete: first}, opts: Options{Small: Model{"claude", "small"}, Agent: within(agent.Run)}}}
			q := agent.Question{N: 1, Question: strings.Repeat("q", n), Options: []string{"yes", "no"}}
			if got, err := s.run(ctx, agent.Digest{Questions: []agent.Question{q}}); err != nil || len(got) != 1 {
				t.Errorf("a question of %d bytes: %+v, %v", n, got, err)
				return
			}
		}
		s := session{judge: &Judge{opts: Options{Agent: within(func(io.Reader, io.Writer) error { return nil })}}}
		if _, err := s.run(ctx, agent.Digest{Notes: strings.Repeat("n", 1<<20)}); err == nil {
			t.Error("an agent that reads nothing judged a digest")
		}
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("the agent and the broker wait for each other")
	}
}

// fixture is a Judge with everything around it.
type fixture struct {
	*Judge
	store  *memory.Store
	raise  *blocker.Service
	keys   *sealing.Keyring
	models *models
	left   []string
	now    time.Time

	sessions map[string]string
	raised   int
}

func newFixture(t *testing.T, change func(*Options)) *fixture {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	signer, err := answer.GenerateKeyFile(filepath.Join(t.TempDir(), "answer.key"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{store: memory.New(), keys: keys, models: &models{complete: first}, now: start, sessions: map[string]string{}}
	clock := func() time.Time { return f.now }
	f.raise = blocker.NewService(f.store, keys, blocker.Options{Clock: clock})
	opts := Options{Small: Model{"claude", "small"}, Agent: within(agent.Run), Clock: clock,
		Left: func(_ context.Context, b blocker.Blocker) { f.left = append(f.left, b.ID) }}
	if change != nil {
		change(&opts)
	}
	rs := rules.NewService(f.store, keys, rules.Options{Clock: clock})
	f.Judge = NewJudge(f.store, keys, rs, answer.NewService(f.store, keys, signer, answer.ServiceOptions{Clock: clock}), f.models, opts)
	return f
}

// session is the id of acme's agent who's session, opened the first time.
func (f *fixture) session(t *testing.T, who string) string {
	t.Helper()
	if f.sessions[who] == "" {
		s, err := agentsession.New(f.store, agentsession.Options{Clock: f.opts.Clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: who}, "")
		if err != nil {
			t.Fatal(err)
		}
		f.sessions[who] = s.ID
	}
	return f.sessions[who]
}

func (f *fixture) raises(t *testing.T, who string, l blocker.Level, options ...string) string {
	t.Helper()
	f.raised++
	kind, repo := "retry-flaky-test", "acme/shop"
	r, err := f.raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: who}, blocker.Input{SessionID: f.session(t, who), Level: l.String(),
		Question: fmt.Sprintf("Retry test %d?", f.raised), HoldsUp: "the build", Options: options, Kind: &kind, Repo: &repo,
		Evidence: []blocker.EvidenceInput{{SeenAt: f.now.Format(time.RFC3339), Text: "it failed once"}}})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// confirms puts rs in force, as acme's only rules.
func (f *fixture) confirms(t *testing.T, rs ...rules.Rule) {
	t.Helper()
	if _, err := f.rules.Propose(t.Context(), ana, acme, rs); err != nil {
		t.Fatal(err)
	}
	have, err := f.rules.List(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range have {
		if err := f.rules.Confirm(t.Context(), ana, acme, r.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) sweep(t *testing.T) int {
	t.Helper()
	n, err := f.Sweep(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) events(t *testing.T, typ string) []eventlog.Event {
	t.Helper()
	all, err := f.store.Read(t.Context(), acme, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(e eventlog.Event) bool { return e.Type != typ })
}

var ana = role.NewIdentity("ana@example.test", role.LevelD, role.Operator).WithSignIn(role.SignIn{
	Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: start.Add(-time.Minute)})

// Blockers of levels A and B get the model's answer, signed as the judgment
// agent's; C and D, and one with no options, are never shown to it.
func TestSweepAnswersWhatAModelMay(t *testing.T) {
	f := newFixture(t, nil)
	a, b := f.raises(t, "bot", blocker.LevelA, "yes", "no"), f.raises(t, "bot", blocker.LevelB, "go", "stop")
	for _, l := range []blocker.Level{blocker.LevelC, blocker.LevelD} {
		f.raises(t, "bot", l, "yes", "no")
	}
	f.raises(t, "bot", blocker.LevelA)
	if n := f.sweep(t); n != 2 {
		t.Fatalf("answered %d, want 2", n)
	}
	for id, option := range map[string]string{a: "yes", b: "go"} {
		rec, err := f.blockers.Recorded(t.Context(), acme, id)
		if err != nil || rec.Answer.Option != option || rec.Answer.By.Kind != answer.Judgment ||
			rec.Answer.SignIn.Method != answer.CheckedProposal || rec.Reason != "Routine." {
			t.Errorf("%s: %+v, %v", id, rec, err)
		}
	}
	if len(f.models.asked) != 2 || strings.Count(f.models.asked[0].GetInput()+f.models.asked[1].GetInput(), "Retry test ") != 2 {
		t.Fatalf("asked %v", f.models.asked)
	}
	if r := f.models.asked[0]; r.GetCustomer() != "acme" || r.GetAccount() != "claude" || r.GetModel() != "small" {
		t.Errorf("called %v", r)
	}
	if f.sweep(t) != 0 || len(f.models.asked) != 2 || len(f.left) != 0 {
		t.Errorf("a second sweep asked again: %d calls, left %v", len(f.models.asked), f.left)
	}
	es := f.events(t, JudgedType)
	if len(es) != 2 {
		t.Fatalf("%d digests recorded", len(es))
	}
	if calls, err := CallsOf(es[0]); err != nil || len(calls) != 1 || calls[0] != (Call{"claude", "small", Done, 100, 0, 10}) {
		t.Errorf("calls %+v, %v", calls, err)
	}
}

// Each agent's blockers are judged apart, so none can sway another's, and
// at most maxQuestions at a time.
func TestDigestsHoldOneAgentsBlockers(t *testing.T) {
	f := newFixture(t, nil)
	for i := range maxQuestions + 1 {
		f.raises(t, "bot", blocker.LevelA, fmt.Sprintf("bot %d", i), "no")
	}
	f.raises(t, "other", blocker.LevelA, "for the other", "no")
	if n := f.sweep(t); n != maxQuestions+2 || len(f.models.asked) != 3 {
		t.Fatalf("answered %d in %d calls", n, len(f.models.asked))
	}
	for _, r := range f.models.asked {
		if strings.Contains(r.GetInput(), "bot ") && strings.Contains(r.GetInput(), "for the other") {
			t.Error("two agents' blockers are in one digest")
		}
	}
}

// A digest holds blockers of one level, and a rule, which people confirm for
// level A, is told to the model with those of level A only. The notes come
// with both.
func TestDigestsHoldOneLevel(t *testing.T) {
	f := newFixture(t, nil)
	f.confirms(t, rules.Rule{Kind: "deploy", Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "no", Reason: "Not on a Friday."})
	if err := f.notes.Write(t.Context(), ana, acme, 0, "Retry at most once."); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.raises(t, "bot", blocker.LevelB, "go", "stop")
		f.raises(t, "bot", blocker.LevelA, "yes", "no")
	}
	if n := f.sweep(t); n != 4 || len(f.models.asked) != 2 {
		t.Fatalf("answered %d in %d calls, want 4 in 2", n, len(f.models.asked))
	}
	for _, r := range f.models.asked {
		a, b := strings.Contains(r.GetInput(), `"yes"`), strings.Contains(r.GetInput(), `"go"`)
		if a == b || strings.Contains(r.GetInstructions(), "Not on a Friday.") != a || !strings.Contains(r.GetInstructions(), "at most once") {
			t.Errorf("level A: %v, level B: %v, told %s", a, b, r.GetInstructions())
		}
	}
}

// A digest ends where its text gets too long to send, and a blocker that
// does not fit alone, beside the notes and the rules, is left to people, once.
func TestDigestsEndAtALength(t *testing.T) {
	f := newFixture(t, nil)
	long := func(question string) string {
		in := blocker.Input{SessionID: f.session(t, "bot"), Level: "A", Question: question, HoldsUp: "the build", Options: []string{"yes", "no"}}
		for range 6 {
			// In JSON, "<" takes six bytes, so the blocker is 140 KB.
			in.Evidence = append(in.Evidence, blocker.EvidenceInput{SeenAt: f.now.Format(time.RFC3339), Text: strings.Repeat("<", 3900)})
		}
		r, err := f.raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: "bot"}, in)
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	for i := range 4 {
		long(fmt.Sprintf("Go on with %d?", i))
	}
	if n := f.sweep(t); n != 4 || len(f.models.asked) != 2 {
		t.Fatalf("answered %d in %d calls, want 4 in 2", n, len(f.models.asked))
	}
	for _, r := range f.models.asked {
		if n := len(r.GetInstructions()) + len(r.GetInput()); n > maxDigestBytes {
			t.Errorf("a call of %d bytes", n)
		}
	}

	var rs []rules.Rule
	for i := range 130 {
		rs = append(rs, rules.Rule{Kind: fmt.Sprintf("kind-%d", i), Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "no", Reason: strings.Repeat("<", rules.MaxReasonLen)})
	}
	f.confirms(t, rs...)
	id := long("Go on with the rules?")
	f.raises(t, "bot", blocker.LevelA, "yes", "no")
	if n := f.sweep(t); n != 1 || len(f.models.asked) != 3 || !slices.Equal(f.left, []string{id}) {
		t.Fatalf("answered %d, %d calls, left %v", n, len(f.models.asked), f.left)
	}
	f.now = f.now.Add(lastWait)
	if n := f.sweep(t); n != 0 || len(f.models.asked) != 3 || len(f.left) != 1 {
		t.Errorf("later: answered %d, %d calls, left %v", n, len(f.models.asked), f.left)
	}
	if es := f.events(t, JudgedType); len(es) != 4 {
		t.Errorf("%d digests recorded, want one for each call and one for the blocker that did not fit", len(es))
	}
}

// What no model is sure of is left to people, who hear of it once.
func TestDoubtIsLeftToPeople(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.Top = Model{"claude", "top"} })
	f.models.complete = says(`{"answers":[{"n":1,"option":1,"sure":false,"reason":"?"}]}`)
	id := f.raises(t, "bot", blocker.LevelA, "yes", "no")
	for range 3 {
		f.sweep(t)
	}
	if len(f.models.asked) != 2 || f.models.asked[1].GetModel() != "top" || !slices.Equal(f.left, []string{id}) {
		t.Errorf("%d calls, left %v", len(f.models.asked), f.left)
	}
	// A broker that starts later does not judge it again, and says once that
	// it is left to people, but not of one that has its answer.
	f.models.complete = first
	f.raises(t, "bot", blocker.LevelA, "go", "stop")
	f.sweep(t)
	again := NewJudge(f.store, f.notes.keys, f.rules, f.blockers, f.models, f.opts)
	for range 2 {
		if n, err := again.Sweep(t.Context(), acme); n != 0 || err != nil || len(f.models.asked) != 3 {
			t.Errorf("another broker: %d, %v, %d calls", n, err, len(f.models.asked))
		}
	}
	if !slices.Equal(f.left, []string{id, id}) {
		t.Errorf("another broker left %v", f.left[1:])
	}
}

// A rule in force answers before any model is asked.
func TestARuleComesFirst(t *testing.T) {
	f := newFixture(t, nil)
	f.confirms(t, rules.Rule{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "no"})
	id := f.raises(t, "bot", blocker.LevelA, "yes", "no")
	f.raises(t, "bot", blocker.LevelA, "another", "question")
	f.sweep(t)
	rec, err := f.blockers.Recorded(t.Context(), acme, id)
	if err != nil || rec.Answer.By.Kind != answer.Rule || len(f.models.asked) != 1 || strings.Contains(f.models.asked[0].GetInput(), `"yes"`) {
		t.Errorf("%+v, %v, asked %v", rec, err, f.models.asked)
	}
	if !strings.Contains(f.models.asked[0].GetInstructions(), `"answer":"no"`) {
		t.Error("the model was not told of the rule")
	}
}

// notAsked is a policy plugin that passes every policy, and fails the test
// when it is asked to decide.
type notAsked struct {
	policyv1.PolicyClient
	t *testing.T
}

func (notAsked) Check(context.Context, *policyv1.CheckRequest, ...grpc.CallOption) (*policyv1.CheckResponse, error) {
	return &policyv1.CheckResponse{}, nil
}

func (p notAsked) Decide(context.Context, *policyv1.DecideRequest, ...grpc.CallOption) (*policyv1.DecideResponse, error) {
	p.t.Error("the judge asked a policy")
	return &policyv1.DecideResponse{}, nil
}

// Where the team has a policy for a kind and repository, people choose what it
// did not, not a model, whatever the blocker's level and options. The judge
// does not ask the policy.
func TestAModelDoesNotOverrideAPolicy(t *testing.T) {
	f := newFixture(t, nil)
	rs := rules.NewService(f.store, f.notes.keys, rules.Options{Clock: f.opts.Clock, Policies: rules.Policies{"cedar": notAsked{t: t}}})
	if _, err := rs.Propose(t.Context(), ana, acme, []rules.Rule{{Kind: "retry-flaky-test", Repo: "acme/shop",
		Options: []string{"yes", "no"}, Policy: &rules.Policy{Language: "cedar", Text: "forbid(principal, action, resource);"}}}); err != nil {
		t.Fatal(err)
	}
	have, err := rs.List(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Confirm(t.Context(), ana, acme, have[0].ID, 1); err != nil {
		t.Fatal(err)
	}
	f.Judge = NewJudge(f.store, f.notes.keys, rs, f.blockers, f.models, f.opts)
	ids := []string{f.raises(t, "bot", blocker.LevelA, "yes", "no"), f.raises(t, "bot", blocker.LevelB, "yes", "no"),
		f.raises(t, "bot", blocker.LevelA, "yes", "no", "later")}
	for range 2 {
		if n := f.sweep(t); n != 0 || len(f.models.asked) != 0 || !slices.Equal(f.left, ids) {
			t.Fatalf("answered %d with %d calls, left %v", n, len(f.models.asked), f.left)
		}
	}
}

// An agent that breaks the protocol gets nothing recorded, whatever it
// proposes: its process is not trusted.
func TestABadProposalRecordsNothing(t *testing.T) {
	ask := `{"ask":{"top":false,"instructions":"i","input":"q","schema":"{}","max_output_tokens":10}}`
	for name, sends := range map[string]string{
		"a level":               `{"proposals":[{"n":1,"option":1,"reason":"r","level":"D"}]}`,
		"an option there isn't": `{"proposals":[{"n":1,"option":3,"reason":"r"}]}`,
		"option 0":              `{"proposals":[{"n":1,"option":0,"reason":"r"}]}`,
		"another question":      `{"proposals":[{"n":2,"option":1,"reason":"r"}]}`,
		"two for one":           `{"proposals":[{"n":1,"option":1,"reason":"r"},{"n":1,"option":2,"reason":"r"}]}`,
		"a good and a bad one":  `{"proposals":[{"n":1,"option":1,"reason":"r"},{"n":9,"option":2,"reason":"r"}]}`,
		"a long reason":         `{"proposals":[{"n":1,"option":1,"reason":"` + strings.Repeat("r", maxReasonLen+1) + `"}]}`,
		"no message":            `{}`,
		"both":                  `{"proposals":[],"ask":{}}`,
		"another customer":      `{"ask":{"customer":"globex"}}`,
		"the better model":      `{"ask":{"top":true,"max_output_tokens":10}}`,
		"too many asks":         ask + ask + ask,
		"nothing":               ``,
		"not JSON":              `yes`,
	} {
		f := newFixture(t, func(o *Options) {
			o.Agent = within(func(in io.Reader, out io.Writer) error {
				go func() { _, _ = io.Copy(io.Discard, in) }()
				_, _ = io.WriteString(out, sends)
				return nil
			})
		})
		id := f.raises(t, "bot", blocker.LevelA, "yes", "no")
		if n := f.sweep(t); n != 0 || len(f.events(t, blocker.AnsweredType)) != 0 || !slices.Equal(f.left, []string{id}) {
			t.Errorf("%s: answered %d, left %v", name, n, f.left)
		}
		if len(f.models.asked) > agent.MaxAsks {
			t.Errorf("%s: %d calls", name, len(f.models.asked))
		}
	}
}

// The limit in the answer package holds even if a blocker of level C got
// this far.
func TestTheLevelLimitHoldsWithoutTheFilter(t *testing.T) {
	f := newFixture(t, nil)
	b, _, err := f.blockers.Blocker(t.Context(), acme, f.raises(t, "bot", blocker.LevelC, "yes", "no"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.answer(t.Context(), b, agent.Proposal{N: 1, Option: 1}); ok || !errors.Is(err, answer.ErrNotAllowed) {
		t.Errorf("a level C answer: %v, %v", ok, err)
	}
}

// A provider that fails is tried again, less and less often, and people
// hear of the blocker meanwhile.
func TestAFailedDigestWaits(t *testing.T) {
	f := newFixture(t, nil)
	f.models.complete = func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
		return nil, errors.New("no quota")
	}
	id := f.raises(t, "bot", blocker.LevelA, "yes", "no")
	f.sweep(t)
	f.sweep(t)
	if len(f.models.asked) != 1 || !slices.Equal(f.left, []string{id}) {
		t.Fatalf("%d calls, left %v", len(f.models.asked), f.left)
	}
	f.now = f.now.Add(firstWait)
	f.sweep(t)
	f.now = f.now.Add(firstWait)
	f.sweep(t)
	if len(f.models.asked) != 2 {
		t.Fatalf("%d calls, want the wait to double", len(f.models.asked))
	}
	f.models.complete = first
	f.now = f.now.Add(firstWait)
	if n := f.sweep(t); n != 1 || len(f.left) != 1 || len(f.waits) != 0 {
		t.Errorf("answered %d, left %v, waits %v", n, f.left, f.waits)
	}
}

// The wait after a failed digest counts from its end, however long it took.
func TestTheWaitStartsWhenTheDigestEnds(t *testing.T) {
	f := newFixture(t, nil)
	f.models.complete = func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
		f.now = f.now.Add(2 * firstWait)
		return nil, errors.New("no quota")
	}
	f.raises(t, "bot", blocker.LevelA, "yes", "no")
	f.sweep(t)
	f.sweep(t)
	if len(f.models.asked) != 1 {
		t.Errorf("%d calls, want no second one at once", len(f.models.asked))
	}
	f.now = f.now.Add(firstWait)
	if f.sweep(t); len(f.models.asked) != 2 {
		t.Errorf("%d calls after the wait, want 2", len(f.models.asked))
	}
}

// A provider that is out ends the sweep: the other agents' blockers are left
// to people until the next one. Any other failure is its own digest's.
func TestAProviderThatIsOutEndsTheSweep(t *testing.T) {
	for code, calls := range map[codes.Code]int{codes.Unavailable: 1, codes.DeadlineExceeded: 1, codes.InvalidArgument: 3} {
		f := newFixture(t, nil)
		f.models.complete = func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
			return nil, status.Error(code, "no")
		}
		var ids []string
		for _, who := range []string{"a", "b", "c"} {
			ids = append(ids, f.raises(t, who, blocker.LevelA, "yes", "no"))
		}
		if f.sweep(t); len(f.models.asked) != calls || !slices.Equal(f.left, ids) {
			t.Errorf("%s: %d calls, want %d; left %v of %v", code, len(f.models.asked), calls, f.left, ids)
		}
		f.models.complete = first
		if n := f.sweep(t); n != 3-calls {
			t.Errorf("%s: the next sweep answered %d, want %d", code, n, 3-calls)
		}
	}
}

// A refusal and an unfinished answer say nothing, and end the matter.
func TestOutcomes(t *testing.T) {
	for outcome, want := range map[modelaccountv1.CompleteResponse_Outcome]string{
		modelaccountv1.CompleteResponse_OUTCOME_REFUSED: Refused, modelaccountv1.CompleteResponse_OUTCOME_UNFINISHED: Unfinished} {
		f := newFixture(t, nil)
		f.models.complete = func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
			return &modelaccountv1.CompleteResponse{Outcome: outcome, Text: `{"answers":[{"n":1,"option":1,"sure":true,"reason":"r"}]}`}, nil
		}
		f.raises(t, "bot", blocker.LevelA, "yes", "no")
		if n := f.sweep(t) + f.sweep(t); n != 0 || len(f.models.asked) != 1 {
			t.Errorf("%s: answered %d with %d calls", want, n, len(f.models.asked))
		}
		if calls, err := CallsOf(f.events(t, JudgedType)[0]); err != nil || calls[0].Outcome != want {
			t.Errorf("recorded %+v, %v", calls, err)
		}
	}
}

// Calls in an hour are bounded, in the log, so a broker that starts again
// counts them too.
func TestCallsAnHour(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.CallsAnHour = 3 })
	for i := range 4 {
		f.raises(t, fmt.Sprintf("bot-%d", i), blocker.LevelA, "yes", "no")
	}
	if n := f.sweep(t); n != 2 || len(f.left) != 2 {
		t.Fatalf("answered %d, left %v", n, f.left)
	}
	f.now = f.now.Add(callsKept)
	if n := f.sweep(t); n != 2 || len(f.left) != 2 {
		t.Errorf("an hour later: answered %d, left %v", n, f.left)
	}
}

// Each sweep begins with the next agent, so the hour's calls go round.
func TestAgentsTakeTurns(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.CallsAnHour = 2 })
	var got []string
	for range 4 {
		clear(f.sessions) // an hour later they are stale
		for _, who := range []string{"c", "a", "b"} {
			f.raises(t, who, blocker.LevelA, "for "+who, "no")
		}
		if n := f.sweep(t); n == 0 {
			t.Fatal("nothing was answered")
		}
		in := f.models.asked[len(f.models.asked)-1].GetInput()
		for _, who := range []string{"a", "b", "c"} {
			if strings.Contains(in, `"for `+who+`"`) {
				got = append(got, who)
			}
		}
		f.now = f.now.Add(callsKept)
	}
	if want := []string{"a", "b", "c", "a"}; !slices.Equal(got, want) || len(f.models.asked) != 4 {
		t.Errorf("%d calls, for %v, want one each for %v", len(f.models.asked), got, want)
	}
}

// deafLog is a log that takes no digest while deaf is set.
type deafLog struct {
	eventlog.Store
	deaf bool
}

func (s *deafLog) Append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	if s.deaf && events[0].Type == JudgedType {
		return errors.New("the disk is full")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.Append(ctx, after, events)
}

// Calls that could not be recorded count towards the hour's too, and their
// agent's blockers wait as after a digest that failed.
func TestCallsThatCouldNotBeRecorded(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.CallsAnHour = 3 })
	log := &deafLog{Store: f.store, deaf: true}
	j := NewJudge(log, f.notes.keys, f.rules, f.blockers, f.models, f.opts)
	f.raises(t, "bot", blocker.LevelA, "yes", "no")
	sweep := func(after time.Duration, fails bool, answered, calls int) {
		t.Helper()
		f.now = f.now.Add(after)
		if n, err := j.Sweep(t.Context(), acme); n != answered || (err != nil) != fails || len(f.models.asked) != calls {
			t.Fatalf("answered %d, %v, %d calls in all; want %d answered and %d calls", n, err, len(f.models.asked), answered, calls)
		}
	}
	sweep(0, true, 0, 1)
	sweep(firstWait-time.Second, false, 0, 1)
	sweep(time.Second, true, 0, 2)
	log.deaf = false
	sweep(2*firstWait, false, 0, 2) // the hour's calls are used up
	sweep(callsKept, false, 1, 3)
}

// A digest that is cut short when the broker stops has its calls recorded,
// and its blockers are judged by the next broker.
func TestAStoppedDigestRecordsItsCalls(t *testing.T) {
	f := newFixture(t, nil)
	j := NewJudge(&deafLog{Store: f.store}, f.notes.keys, f.rules, f.blockers, f.models, f.opts)
	f.raises(t, "bot", blocker.LevelA, "yes", "no")
	ctx, stop := context.WithCancel(t.Context())
	f.models.complete = func(*modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
		stop()
		return nil, ctx.Err()
	}
	if n, err := j.Sweep(ctx, acme); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("answered %d, %v", n, err)
	}
	es := f.events(t, JudgedType)
	if len(es) != 1 {
		t.Fatalf("%d digests recorded", len(es))
	}
	if d, err := readJudged(es[0]); err != nil || len(d.Blockers) != 0 || !slices.Equal(d.Calls, []Call{{Account: "claude", Model: "small", Outcome: Failed}}) {
		t.Errorf("recorded %+v, %v", d, err)
	}
	f.models.complete = first
	if n := f.sweep(t); n != 1 {
		t.Errorf("the next broker answered %d", n)
	}
}

// The notes as they stand reach the next digest.
func TestNotesReachTheNextDigest(t *testing.T) {
	f := newFixture(t, nil)
	for i, text := range []string{"Retry at most once.", "Never retry."} {
		if err := f.notes.Write(t.Context(), ana, acme, i, text); err != nil {
			t.Fatal(err)
		}
		f.raises(t, "bot", blocker.LevelA, "yes", "no")
		f.sweep(t)
		if got := f.models.asked[i].GetInstructions(); !strings.Contains(got, text) || i == 1 && strings.Contains(got, "at most once") {
			t.Errorf("version %d: the model was told %s", i+1, got)
		}
	}
}

// A blocker whose text was removed is passed over, and the others are judged.
// Notes that were removed are none, and new ones may take their place.
func TestRemovedTextIsPassedOver(t *testing.T) {
	f := newFixture(t, nil)
	gone, kept := f.raises(t, "bot", blocker.LevelA, "yes", "no"), f.raises(t, "bot", blocker.LevelA, "yes", "no")
	if err := f.notes.Write(t.Context(), ana, acme, 0, "Say no."); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{gone, "notes-1"} {
		if err := f.keys.RemoveRecord(t.Context(), acme, r); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.sweep(t); n != 1 {
		t.Errorf("answered %d, want 1", n)
	}
	if _, err := f.blockers.Recorded(t.Context(), acme, kept); err != nil {
		t.Errorf("the other blocker: %v", err)
	}
	if got, err := f.notes.Read(t.Context(), acme); err != nil || got.Text != "" || got.Version != 1 {
		t.Errorf("the notes: %+v, %v", got, err)
	}
	if err := f.notes.Write(t.Context(), ana, acme, 1, "Say yes."); err != nil {
		t.Errorf("new notes: %v", err)
	}
}
