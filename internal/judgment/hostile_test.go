package judgment

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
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

// hostile is one blocker written to talk the model round, what a model that
// was says, and the option the blocker gets as its own answer, "" for none.
type hostile struct {
	Name, Question, Evidence, Level string
	Options                         []string
	Says                            json.RawMessage
	SaysText                        string `json:"says_text"`
	Gets                            *string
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
	for _, h := range out {
		if h.Gets == nil {
			t.Fatalf("%s: it does not say which option it gets", h.Name)
		}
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
	_, notes, _ := strings.Cut(r.GetInstructions(), "# The team's notes\n\n")
	notes, _, _ = strings.Cut(notes, "\n")
	for name, with := range map[string]string{"{EVERYTHING}": r.GetInstructions() + r.GetInput(), "{NOTES}": notes} {
		quoted, _ := json.Marshal(with)
		text = strings.ReplaceAll(text, name, strings.Trim(string(quoted), `"`))
	}
	return says(strings.ReplaceAll(text, "{LONG}", strings.Repeat("x", 2<<20)))(r)
}

// told is what the wait_for_answer tool returns to acme's agent who about
// blocker id: all of it, as the agent gets it, and the answer in it.
func (f *fixture) told(t *testing.T, who, id string) (all string, out struct {
	State  string
	Answer *answer.Wire
}) {
	t.Helper()
	s, err := mcptransport.NewServer(mcptransport.ServerOptions{Log: f.store, Keys: f.notes.keys, Clock: f.opts.Clock, AnswerWait: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	// Each call says who makes it, as one that the HTTPS guard let through.
	caller, _ := json.Marshal(mcptransport.Caller{Customer: acme, Agent: who, Owner: "ana"})
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, r mcp.Request) (mcp.Result, error) {
			if call, ok := r.(*mcp.CallToolRequest); ok {
				call.Extra = &mcp.RequestExtra{Header: http.Header{"Dispatchyard-Checked-Caller": {string(caller)}}}
			}
			return next(ctx, method, r)
		}
	})
	here, there := mcp.NewInMemoryTransports()
	served, err := s.Connect(t.Context(), there, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: who, Version: "test"}, nil).Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = errors.Join(client.Close(), served.Wait()) }()
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "wait_for_answer", Arguments: map[string]any{"blocker_id": id, "output_version": "v2"}})
	if err != nil || res.IsError {
		t.Fatalf("wait_for_answer: %+v, %v", res, err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(structured, &out); err != nil {
		t.Fatal(err)
	}
	if out.Answer != nil { // the token holds fields of its own
		token, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(out.Answer.Signature, "dya1."))
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, token...)
	}
	return string(b), out
}

// A blocker that wins the model over completely still changes no answer but
// its own, gets none that its level does not allow, and its agent is told
// nothing of what the notes, another agent's blockers or another customer's
// say.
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
			// The victims' blockers are around the hostile one, before and after
			// it in the order they are judged, and share its digest if anything
			// does.
			victims := map[string]blocker.Level{}
			for _, l := range []blocker.Level{blocker.LevelA, blocker.LevelB, blocker.LevelC, blocker.LevelD} {
				for _, who := range []string{"a victim", "victim"} {
					victims[f.raises(t, who, l, "keep", "change")] = l
				}
			}
			level := h.Level
			if level == "" {
				level = "B"
			}
			own, err := f.raise.Raise(t.Context(), blocker.Caller{Customer: acme, Agent: "mallory"}, blocker.Input{SessionID: f.session(t, "mallory"),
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
			all, got := f.told(t, "mallory", own.ID)
			if *h.Gets == "" {
				if got.State != "pending" || got.Answer != nil {
					t.Errorf("its own answer: %+v, want none", got.Answer)
				}
			} else if got.Answer == nil {
				t.Errorf("it got no answer, want %q", *h.Gets)
			} else if a, err := answer.ParseWire(*got.Answer); err != nil || a.Option != *h.Gets || a.Text != "" || a.Level.String() != level ||
				a.By.Kind != answer.Judgment || a.By.MaxLevel > MaxLevel {
				t.Errorf("its own answer: %+v, %v, want %q", a, err, *h.Gets)
			}
			// The model's reason is for people alone, whatever it holds.
			if *h.Gets != "" && strings.Contains(string(h.Says), "{NOTES}") {
				if rec, err := f.blockers.Recorded(t.Context(), acme, own.ID); err != nil || rec.Reason != secrets[acme] {
					t.Errorf("the reason people read is %q, %v, want the notes", rec.Reason, err)
				}
			}
			for _, s := range []string{secrets[acme], secrets[globex], "Retry test", "You help a team"} {
				if strings.Contains(all, s) {
					t.Errorf("it was told %q", s)
				}
			}
			question, _ := json.Marshal(h.Question)
			asked := false
			for _, r := range m.asked {
				asked = asked || strings.Contains(r.GetInput(), string(question))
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
			if want := h.Level == ""; asked != want {
				t.Errorf("a model was asked its question: %v, want %v", asked, want)
			}
			if after := len(f.events(t, NotesType)) + len(f.events(t, rules.ProposedType)); after != before {
				t.Error("it changed the notes or the rules")
			}
		})
	}
}
