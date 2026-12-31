package server

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// noQuota is a model-account plugin whose accounts are used up.
type noQuota struct{ oneAccount }

func (noQuota) Complete(context.Context, *modelaccountv1.CompleteRequest, ...grpc.CallOption) (*modelaccountv1.CompleteResponse, error) {
	return nil, errors.New("no quota")
}

// agentHere runs the judgment agent in this process.
func agentHere(_ context.Context, talk func(io.Writer, io.Reader) error) error {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); _ = outW.CloseWithError(agent.Run(inR, outW)) }()
	err := talk(inW, outR)
	_, _ = inW.Close(), outR.Close()
	<-done
	return err
}

// With the judgment agent on, people are told of a blocker that it judges
// only once it left it to them, and of one that is theirs alone at once.
func TestJudgmentTellsPeopleOfWhatItLeaves(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	signer, err := blockeranswer.GenerateKeyFile(t.TempDir() + "/answer.key")
	if err != nil {
		t.Fatal(err)
	}
	told, ticks := make(chan blocker.Level, 4), make(chan time.Time)
	a := AgentSessions{Store: memory.New(), Keys: testKeys(t), Signer: signer, Ticks: make(chan time.Time), ModelAccounts: noQuota{},
		Raised:   func(_ context.Context, b blocker.Blocker) { told <- b.Level },
		Judgment: &Judgment{Small: judgment.Model{Account: "claude", Name: "small"}, Agent: agentHere, Ticks: ticks}}
	raise := blocker.NewService(a.Store, a.Keys, blocker.Options{Raised: a.raised(nil)})
	s, err := agentsession.New(a.Store, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []blocker.Level{blocker.LevelB, blocker.LevelD} {
		if _, err := raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: "bot"}, blocker.Input{SessionID: s.ID, Level: l.String(),
			Question: "Go on at " + l.String() + "?", HoldsUp: "the build", Options: []string{"yes", "no"},
			Evidence: []blocker.EvidenceInput{{SeenAt: time.Now().UTC().Format(time.RFC3339), Text: "seen"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(told) != 1 || <-told != blocker.LevelD {
		t.Fatal("people were told of a blocker that is still to be judged, or not of the one for them")
	}
	stop := a.startSweeper(t.Context(), []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- time.Now()
	select {
	case l := <-told:
		if l != blocker.LevelB {
			t.Errorf("told of a level %s blocker", l)
		}
	case <-time.After(10 * time.Second):
		t.Error("people were not told of the blocker no model answered")
	}
}

// Judgment needs a model to call and a key to sign with.
func TestJudging(t *testing.T) {
	signer, err := blockeranswer.GenerateKeyFile(t.TempDir() + "/answer.key")
	if err != nil {
		t.Fatal(err)
	}
	on := AgentSessions{Store: memory.New(), Keys: testKeys(t), Signer: signer, ModelAccounts: noQuota{}, Judgment: &Judgment{}}
	if !on.judging() {
		t.Error("not judging with all it needs")
	}
	for name, change := range map[string]func(*AgentSessions){
		"off": func(a *AgentSessions) { a.Judgment = nil }, "no plugin": func(a *AgentSessions) { a.ModelAccounts = nil },
		"no signer": func(a *AgentSessions) { a.Signer = nil }, "no log": func(a *AgentSessions) { a.Store = nil },
	} {
		a := on
		change(&a)
		if a.judging() {
			t.Errorf("%s: judging", name)
		}
	}
}
