package judgment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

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

// within runs run as the judgment agent, in this process.
func within(run func(io.Reader, io.Writer) error) Runner {
	return func(_ context.Context, talk func(io.Writer, io.Reader) error) error {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan struct{})
		go func() { defer close(done); _ = outW.CloseWithError(run(inR, outW)) }()
		err := talk(inW, outR)
		_ = inW.Close()
		_ = outR.Close()
		<-done
		return err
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

func (f *fixture) raises(t *testing.T, who string, l blocker.Level, options ...string) string {
	t.Helper()
	if f.sessions[who] == "" {
		s, err := agentsession.New(f.store, agentsession.Options{Clock: f.opts.Clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: who}, "")
		if err != nil {
			t.Fatal(err)
		}
		f.sessions[who] = s.ID
	}
	f.raised++
	kind, repo := "retry-flaky-test", "acme/shop"
	r, err := f.raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: who}, blocker.Input{SessionID: f.sessions[who], Level: l.String(),
		Question: fmt.Sprintf("Retry test %d?", f.raised), HoldsUp: "the build", Options: options, Kind: &kind, Repo: &repo,
		Evidence: []blocker.EvidenceInput{{SeenAt: f.now.Format(time.RFC3339), Text: "it failed once"}}})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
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
	if len(f.models.asked) != 1 || strings.Count(f.models.asked[0].GetInput(), "Retry test ") != 2 {
		t.Fatalf("asked %v", f.models.asked)
	}
	if r := f.models.asked[0]; r.GetCustomer() != "acme" || r.GetAccount() != "claude" || r.GetModel() != "small" {
		t.Errorf("called %v", r)
	}
	if f.sweep(t) != 0 || len(f.models.asked) != 1 || len(f.left) != 0 {
		t.Errorf("a second sweep asked again: %d calls, left %v", len(f.models.asked), f.left)
	}
	es := f.events(t, JudgedType)
	if len(es) != 1 {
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
	// A broker that starts later does not judge it again.
	again := NewJudge(f.store, f.notes.keys, f.rules, f.blockers, f.models, f.opts)
	if n, err := again.Sweep(t.Context(), acme); n != 0 || err != nil || len(f.models.asked) != 2 {
		t.Errorf("another broker: %d, %v, %d calls", n, err, len(f.models.asked))
	}
}

// A rule in force answers before any model is asked.
func TestARuleComesFirst(t *testing.T) {
	f := newFixture(t, nil)
	if _, err := f.rules.Propose(t.Context(), ana, acme, []rules.Rule{{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "no"}}); err != nil {
		t.Fatal(err)
	}
	have, err := f.rules.List(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.rules.Confirm(t.Context(), ana, acme, have[0].ID, 1); err != nil {
		t.Fatal(err)
	}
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

// choosesNothing is a policy plugin whose policies choose no option.
type choosesNothing struct{ policyv1.PolicyClient }

func (choosesNothing) Check(context.Context, *policyv1.CheckRequest, ...grpc.CallOption) (*policyv1.CheckResponse, error) {
	return &policyv1.CheckResponse{}, nil
}

func (choosesNothing) Decide(context.Context, *policyv1.DecideRequest, ...grpc.CallOption) (*policyv1.DecideResponse, error) {
	return &policyv1.DecideResponse{}, nil
}

// Where the team's own policy chose nothing, people choose, not a model.
func TestAModelDoesNotOverrideAPolicy(t *testing.T) {
	f := newFixture(t, nil)
	rs := rules.NewService(f.store, f.notes.keys, rules.Options{Clock: f.opts.Clock, Policies: rules.Policies{"cedar": choosesNothing{}}})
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
	id := f.raises(t, "bot", blocker.LevelA, "yes", "no")
	for range 2 {
		if n := f.sweep(t); n != 0 || len(f.models.asked) != 0 || !slices.Equal(f.left, []string{id}) {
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
