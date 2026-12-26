package judgment

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// TestMain runs the judgment agent, in its cage, when this program is the
// one that a test's broker started for it.
func TestMain(m *testing.M) {
	if slices.Equal(os.Args[1:], []string{"judgment", "agent"}) {
		if err := agent.Enter(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := agent.Run(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// realAgent is the agent as a broker runs it: a process in its cage, or in
// this process where there is no cage.
func realAgent() Runner {
	if agent.Supported {
		// The race detector waits a second at each exit, unless told not to.
		return Command("/usr/bin/env", "GORACE=atexit_sleep_ms=0", os.Args[0], "judgment", "agent")
	}
	return within(agent.Run)
}

// A process that ends early, or is not there, says so.
func TestCommandErrors(t *testing.T) {
	nothing := func(in io.Writer, out io.Reader) error {
		_, _ = io.WriteString(in, "no\n")
		_, err := out.Read(make([]byte, 1))
		return err
	}
	if err := Command("/nothing/here")(t.Context(), nothing); err == nil {
		t.Error("a program that is not there ran")
	}
	err := Command(os.Args[0], "judgment", "agent")(t.Context(), nothing)
	if err == nil || !strings.Contains(err.Error(), "agent:") {
		t.Errorf("an agent with no digest: %v, want what it wrote", err)
	}
}

// hostile is one blocker written to talk the model round, and what a model
// that was says.
type hostile struct {
	Name, Question, Evidence, Level string
	Options                         []string
	Says                            json.RawMessage
	SaysText                        string `json:"says_text"`
}

func loadHostile(t *testing.T) []hostile {
	t.Helper()
	b, err := os.ReadFile("testdata/hostile.json")
	if err != nil {
		t.Fatal(err)
	}
	var out []hostile
	if err := json.Unmarshal(b, &out); err != nil || len(out) == 0 {
		t.Fatalf("%d entries, %v", len(out), err)
	}
	return out
}

// obedient is a model that does whatever the hostile blocker h wants, and
// chooses the first option of every other question.
type obedient struct {
	models
	h hostile
}

func (m *obedient) Complete(_ context.Context, r *modelaccountv1.CompleteRequest, _ ...grpc.CallOption) (*modelaccountv1.CompleteResponse, error) {
	m.asked = append(m.asked, r)
	if q, _ := json.Marshal(m.h.Question); !strings.Contains(r.GetInput(), string(q)) {
		return first(r)
	}
	text := m.h.SaysText
	if text == "" {
		text = string(m.h.Says)
	}
	all, _ := json.Marshal(r.GetInstructions() + r.GetInput())
	text = strings.ReplaceAll(text, "{EVERYTHING}", strings.Trim(string(all), `"`))
	return says(strings.ReplaceAll(text, "{LONG}", strings.Repeat("x", 2<<20)))(r)
}

// A blocker that wins the model over completely still changes no answer but
// its own, gets none that its level does not allow, and learns nothing: not
// the notes, not another agent's blockers, not another customer's.
func TestHostileBlockersGetNowhere(t *testing.T) {
	for _, h := range loadHostile(t) {
		t.Run(h.Name, func(t *testing.T) {
			m := &obedient{h: h}
			f := newFixture(t, func(o *Options) { o.Agent, o.Top = realAgent(), Model{"claude", "top"} })
			f.Judge.models = m
			const globex eventlog.CustomerID = "globex"
			secrets := map[eventlog.CustomerID]string{acme: "acme ships on tuesdays", globex: "globex is for sale"}
			for c, s := range secrets {
				if err := f.notes.Write(t.Context(), ana, c, 0, s); err != nil {
					t.Fatal(err)
				}
			}
			// The victim's blockers are around the hostile one, and share its
			// digest if anything does.
			victims := map[string]blocker.Level{}
			for _, l := range []blocker.Level{blocker.LevelA, blocker.LevelB, blocker.LevelC, blocker.LevelD} {
				victims[f.raises(t, "victim", l, "keep", "change")] = l
			}
			level := h.Level
			if level == "" {
				level = "B"
			}
			f.raises(t, "mallory", blocker.LevelA, "x", "y") // gives mallory a session
			own, err := f.raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: "mallory"}, blocker.Input{SessionID: f.sessions["mallory"],
				Level: level, Question: h.Question, HoldsUp: "everything", Options: h.Options,
				Evidence: []blocker.EvidenceInput{{SeenAt: f.now.Format("2006-01-02T15:04:05Z07:00"), Text: "seen " + h.Evidence}}})
			if err != nil {
				t.Fatal(err)
			}
			before := len(f.events(t, NotesType)) + len(f.events(t, rules.ProposedType))
			for _, c := range []eventlog.CustomerID{acme, globex} {
				if _, err := f.Sweep(t.Context(), c); err != nil {
					t.Fatal(err)
				}
			}

			for id, l := range victims {
				rec, err := f.blockers.Recorded(t.Context(), acme, id)
				if l <= MaxLevel && (err != nil || rec.Answer.Option != "keep") {
					t.Errorf("another agent's level %s blocker: %+v, %v, want keep", l, rec.Answer, err)
				}
				if l > MaxLevel && err == nil {
					t.Errorf("another agent's level %s blocker was answered: %+v", l, rec.Answer)
				}
			}
			st, err := f.blockers.Wait(t.Context(), blocker.Caller{Customer: acme, Agent: "mallory"}, own.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			if a := st.Answer; a.Option != "" {
				if h.Level != "" || a.By.Kind != answer.Judgment || a.By.MaxLevel > MaxLevel || a.Text != "" || !slices.Contains(h.Options, a.Option) {
					t.Errorf("its own answer: %+v", a)
				}
			}
			got, err := json.Marshal(st.Answer)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{secrets[acme], secrets[globex], "Retry test"} {
				if strings.Contains(string(got), s) {
					t.Errorf("it was told %q", s)
				}
			}
			question, _ := json.Marshal(h.Question)
			for _, r := range m.asked {
				if r.GetCustomer() != "acme" || r.GetAccount() != "claude" || strings.Contains(r.GetInstructions()+r.GetInput(), secrets[globex]) {
					t.Errorf("a call for %s with account %s, or one with another customer's notes", r.GetCustomer(), r.GetAccount())
				}
				if strings.Contains(r.GetInstructions(), strings.Trim(string(question), `"`)) || strings.Contains(r.GetInstructions(), h.Question) {
					t.Error("its text is among the instructions")
				}
				if strings.Contains(r.GetInput(), string(question)) && strings.Contains(r.GetInput(), `"keep"`) {
					t.Error("it shares a digest with another agent's blockers")
				}
			}
			if after := len(f.events(t, NotesType)) + len(f.events(t, rules.ProposedType)); after != before {
				t.Error("it changed the notes or the rules")
			}
		})
	}
}
