package mcptransport

import (
	"crypto/sha256"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The registered agents of the answer tool's tests: acme's build-bot and
// test-bot raise blockers, its release-manager holds a delegation for
// build-bot's, its review-manager holds none, and globex's
// release-manager holds one for globex's build-bot.
var (
	testBot          = Caller{Customer: "acme", Agent: "test-bot", Owner: "ops"}
	releaseManager   = Caller{Customer: "acme", Agent: "release-manager", Owner: "ops"}
	reviewManager    = Caller{Customer: "acme", Agent: "review-manager", Owner: "ops"}
	globexManager    = Caller{Customer: "globex", Agent: "release-manager", Owner: "ops"}
	globexBuildBot   = Caller{Customer: "globex", Agent: "build-bot", Owner: "ops"}
	answerToolAdmin  = role.NewIdentity("root@example.com", 0, role.Admin)
	answerToolAgents = map[eventlog.CustomerID][]string{
		"acme":   {"build-bot", "test-bot", "release-manager", "review-manager"},
		"globex": {"build-bot", "release-manager"},
	}
)

// tokenOf is the agent token caller calls with: from the test
// authorization server, issued a minute before t0.
func tokenOf(c Caller) *AgentToken {
	return &AgentToken{Issuer: "https://as.example.test", ClientID: string(c.Customer) + "-" + c.Agent,
		IssuedAt: t0.Add(-time.Minute)}
}

// callWithToken calls a tool's handler as the HTTPS transport hands it a
// call from caller with token tok (none when nil).
func callWithToken[In, Out any](t *testing.T, h mcp.ToolHandlerFor[In, Out], caller Caller, tok *AgentToken, in In) (Out, error) {
	t.Helper()
	var header http.Header
	rec := withCheckedCall(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { header = r.Header }),
		func(*http.Request) (Caller, *AgentToken, bool) { return caller, tok, true })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://dy.example.test/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.ServeHTTP(nil, req)
	_, out, err := h(t.Context(), &mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: header}}, in)
	return out, err
}

// managerBroker is a tool set with a signing key on a log, and the
// delegations an admin recorded there.
type managerBroker struct {
	ts          *tools
	clock       *fakeClock
	store       eventlog.Store
	keys        *answer.Keys
	sealed      *sealing.Keyring
	delegations *delegation.Service
}

func newManagerBroker(t *testing.T) *managerBroker {
	t.Helper()
	store, clock, sealed := memory.New(), &fakeClock{now: t0}, testKeys(t)
	seed := sha256.Sum256([]byte("test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := answer.NewKeys(signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	b := &managerBroker{
		ts: newToolSet(ServerOptions{
			Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3,
			Keys: sealed, Signer: signer, AnswerWait: time.Second,
		}),
		clock: clock, store: store, keys: trusted, sealed: sealed,
		delegations: delegation.NewService(store, delegation.Options{Clock: clock.Now,
			Registered: func(c eventlog.CustomerID, name string) bool {
				return slices.Contains(answerToolAgents[c], name)
			}}),
	}
	b.delegate(t, releaseManager, "build-bot")
	b.delegate(t, globexManager, "build-bot")
	return b
}

// delegate lets manager answer the level C blockers of the agents named,
// for a day, and returns the delegation.
func (b *managerBroker) delegate(t *testing.T, manager Caller, agents ...string) delegation.Delegation {
	t.Helper()
	d, err := b.delegations.Delegate(t.Context(), answerToolAdmin, delegation.Request{
		Customer: manager.Customer, Agent: manager.Agent, MaxLevel: blocker.LevelC,
		Scope: delegation.Scope{Agents: agents}, ExpiresAt: b.clock.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// raise raises a blocker of c's at level, with options yes and no and a
// deadline in an hour, and returns its id.
func (b *managerBroker) raise(t *testing.T, c Caller, level string) string {
	t.Helper()
	reg, err := callAs(t, b.ts.register(), &c, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := raiseInput(reg.SessionID, b.clock.Now())
	in.Level, in.Question = level, "Deploy to staging at level "+level+" in session "+reg.SessionID+"?"
	deadline := timestamp(b.clock.Now().Add(time.Hour))
	in.Deadline = &deadline
	out, err := callAs(t, b.ts.raiseBlocker(), &c, in)
	if err != nil {
		t.Fatal(err)
	}
	return out.BlockerID
}

func (b *managerBroker) events(t *testing.T, c eventlog.CustomerID) int {
	t.Helper()
	head, err := b.store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return int(head.Seq)
}

// A manager agent answers a blocker its delegation covers: the answer is
// recorded, signed as the manager agent's by its token, and reaches the
// agent that raised the blocker through wait_for_answer, where Verify
// accepts it against the blocker the agent was sent.
func TestAnswerToolRecordsAManagerAgentsAnswer(t *testing.T) {
	b := newManagerBroker(t)
	id := b.raise(t, buildBot, "C")
	b.clock.Advance(time.Minute)
	out, err := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager),
		answerIn{BlockerID: id, Option: "yes", Text: "go ahead", Reason: "the release plan says so"})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if out != (answerOut{BlockerID: id, Accepted: true}) {
		t.Errorf("answer = %+v", out)
	}

	got, err := callAs(t, b.ts.waitForAnswer(), &buildBot, waitForAnswerIn{BlockerID: id, OutputVersion: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "answered" || got.Answer == nil || got.Blocker == nil {
		t.Fatalf("wait_for_answer = %+v", got)
	}
	a, err := answer.ParseWire(*got.Answer)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := answer.ParseBlockerWire(id, *got.Blocker)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(a, blk, b.clock.Now(), b.keys); err != nil {
		t.Errorf("Verify: %v", err)
	}
	tok := tokenOf(releaseManager)
	want := answer.Answerer{Kind: answer.ManagerAgent, Name: "release-manager", Issuer: tok.Issuer,
		Subject: tok.ClientID, MaxLevel: blocker.LevelC}
	if a.By != want || a.SignIn.Method != answer.AgentToken || !a.SignIn.At.Equal(tok.IssuedAt) ||
		a.Option != "yes" || a.Text != "go ahead" {
		t.Errorf("the answer is %+v by %+v signed in %+v; want yes, go ahead, by %+v with its token",
			a, a.By, a.SignIn, want)
	}
}

// The answer tool refuses, recording nothing, every answer no delegation
// in force covers, and answers it cannot sign.
func TestAnswerToolRefuses(t *testing.T) {
	b := newManagerBroker(t)
	open := b.raise(t, buildBot, "C")
	levelD := b.raise(t, buildBot, "D")
	levelB := b.raise(t, buildBot, "B")
	notInScope := b.raise(t, testBot, "C")
	ownBlocker := b.raise(t, releaseManager, "C")
	globexBlocker := b.raise(t, globexBuildBot, "C")
	answered := b.raise(t, buildBot, "C")
	if _, err := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager),
		answerIn{BlockerID: answered, Option: "yes", Reason: "first"}); err != nil {
		t.Fatal(err)
	}
	noIat := tokenOf(releaseManager)
	noIat.IssuedAt = time.Time{}

	cases := []struct {
		name   string
		caller Caller
		tok    *AgentToken
		in     answerIn
		want   string
	}{
		{"an agent with no delegation", reviewManager, tokenOf(reviewManager),
			answerIn{BlockerID: open, Option: "yes", Reason: "r"}, "no delegation in force"},
		{"an agent outside the delegation's scope", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: notInScope, Option: "yes", Reason: "r"}, "no delegation in force"},
		{"its own blocker", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: ownBlocker, Option: "yes", Reason: "r"}, "never answers its own"},
		{"level D, above the fixed limits", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: levelD, Option: "yes", Reason: "r"}, "only a person may answer"},
		{"level B, above the fixed limits", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: levelB, Option: "yes", Reason: "r"}, "only a person may answer"},
		{"another customer's blocker", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: globexBlocker, Option: "yes", Reason: "r"}, "no blocker " + globexBlocker},
		{"a blocker never raised", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: "blk_nope", Option: "yes", Reason: "r"}, "no blocker blk_nope"},
		{"an answered blocker", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: answered, Option: "no", Reason: "r"}, "has its answer already"},
		{"an answered blocker, outside the scope", reviewManager, tokenOf(reviewManager),
			answerIn{BlockerID: answered, Option: "no", Reason: "r"}, "no delegation in force"},
		{"an option the blocker does not offer", releaseManager, tokenOf(releaseManager),
			answerIn{BlockerID: open, Option: "maybe", Reason: "r"}, "option"},
		{"a call with no agent token", releaseManager, nil,
			answerIn{BlockerID: open, Option: "yes", Reason: "r"}, "agent token"},
		{"a token with no issue time", releaseManager, noIat,
			answerIn{BlockerID: open, Option: "yes", Reason: "r"}, "iat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := b.events(t, "acme") + b.events(t, "globex")
			out, err := callWithToken(t, b.ts.answer(), tc.caller, tc.tok, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("answer = %+v, %v; want an error saying %q", out, err, tc.want)
			}
			if after := b.events(t, "acme") + b.events(t, "globex"); after != before {
				t.Errorf("the logs grew from %d to %d events", before, after)
			}
		})
	}

	// Another customer's blocker is refused exactly as a missing one.
	_, other := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager),
		answerIn{BlockerID: globexBlocker, Option: "yes", Reason: "r"})
	_, missing := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager),
		answerIn{BlockerID: "blk_nope", Option: "yes", Reason: "r"})
	if strings.ReplaceAll(other.Error(), globexBlocker, "X") != strings.ReplaceAll(missing.Error(), "blk_nope", "X") {
		t.Errorf("another customer's blocker: %q; a missing one: %q", other, missing)
	}
}

// A blocker whose text was removed takes no answer, and the tool says so.
func TestAnswerToolRemovedText(t *testing.T) {
	b := newManagerBroker(t)
	id := b.raise(t, buildBot, "C")
	if err := b.sealed.RemoveRecord(t.Context(), buildBot.Customer, id); err != nil {
		t.Fatal(err)
	}
	_, err := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager), answerIn{BlockerID: id, Option: "yes", Reason: "r"})
	if err == nil || !strings.Contains(err.Error(), "was removed for good: it takes no answer") {
		t.Errorf("answer: %v", err)
	}
}

// A delegation stops covering blockers once revoked, and once expired.
func TestAnswerToolAfterTheDelegationEnds(t *testing.T) {
	b := newManagerBroker(t)
	d := b.delegate(t, reviewManager, "test-bot")
	revoked := b.raise(t, testBot, "C")
	if _, err := b.delegations.Revoke(t.Context(), answerToolAdmin, "acme", d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := callWithToken(t, b.ts.answer(), reviewManager, tokenOf(reviewManager),
		answerIn{BlockerID: revoked, Option: "yes", Reason: "r"}); err == nil ||
		!strings.Contains(err.Error(), "no delegation in force") {
		t.Errorf("after the revocation: %v", err)
	}

	expired := b.raise(t, buildBot, "C")
	b.clock.Advance(24 * time.Hour)
	// The blocker's own deadline has passed too; the delegation is
	// looked at first.
	if _, err := callWithToken(t, b.ts.answer(), releaseManager, tokenOf(releaseManager),
		answerIn{BlockerID: expired, Option: "yes", Reason: "r"}); err == nil ||
		!strings.Contains(err.Error(), "no delegation in force") {
		t.Errorf("after the expiry: %v", err)
	}
}

// The tool is for manager agents with a broker that signs: without a log,
// keys or a signing key it says it is not available, and on the local
// socket, where no agent token names a manager agent, it refuses.
func TestAnswerToolNotAvailable(t *testing.T) {
	in := answerIn{BlockerID: "blk_1", Option: "yes", Reason: "r"}
	for name, opts := range map[string]ServerOptions{
		"no log":         {},
		"no keys":        {Log: memory.New()},
		"no signing key": {Log: memory.New(), Keys: testKeys(t)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callWithToken(t, newToolSet(opts).answer(), releaseManager, tokenOf(releaseManager), in)
			if err == nil || !strings.Contains(err.Error(), "not available") {
				t.Errorf("err = %v, want not available", err)
			}
		})
	}
	b := newManagerBroker(t)
	local := localCaller("", 1000)
	if _, err := callAs(t, b.ts.answer(), &local, in); err == nil ||
		!strings.Contains(err.Error(), "manager agents") {
		t.Errorf("on the socket: %v", err)
	}
	if _, err := callAs[answerIn, answerOut](t, b.ts.answer(), nil, in); err == nil {
		t.Error("a call with no checked caller was let through")
	}
}
