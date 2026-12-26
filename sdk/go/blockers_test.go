package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

type waitArgs struct {
	BlockerID      string `json:"blocker_id"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	OutputVersion  string `json:"output_version"`
}

// Every case of the shared client fixtures, delivered by a broker as the
// answer to the blocker the agent holds, is handed to the agent exactly when
// its verdict is accept, and refused for the reason the fixture gives
// otherwise.
func TestWaitForAnswerOnTheFixtures(t *testing.T) {
	for _, c := range readFixtures(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.TrustedKeys) == 0 {
				t.Skip("Connect refuses to trust no key; verify's tests check this case")
			}
			var keys []verify.Key
			for _, k := range c.TrustedKeys {
				key, err := verify.ParseKey(k.ID, k.PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, key)
			}
			now, err := time.Parse(time.RFC3339, c.Now)
			if err != nil {
				t.Fatal(err)
			}
			f := newFakeBroker(t)
			f.handle("wait_for_answer", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
				if in := args[waitArgs](t, req); in.BlockerID != c.BlockerID || in.OutputVersion != "v2" {
					t.Errorf("wait_for_answer got %+v", in)
				}
				return map[string]any{"blocker_id": c.BlockerID, "state": "answered", "answer": c.Answer,
					"blocker": c.Blocker}, nil
			})
			cl, err := Connect(t.Context(), Options{
				Endpoint: f.endpoint(), TrustedKeys: keys, Clock: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cl.Close() }()
			v, err := cl.WaitForAnswer(t.Context(), Blocker{ID: c.BlockerID, Copy: c.Blocker})
			if c.Verdict == "accept" {
				if err != nil || v.Signature != c.Answer.Signature {
					t.Errorf("WaitForAnswer = %+v, %v; want the answer", v, err)
				}
				return
			}
			var e *verify.Error
			if !errors.As(err, &e) || string(e.Reason) != c.Verdict {
				t.Errorf("WaitForAnswer: %v, want a refusal for %s", err, c.Verdict)
			}
			if v != (verify.Verified{}) {
				t.Errorf("a refused answer reached the agent: %+v", v)
			}
		})
	}
}

// raisedFixture is the raise_blocker input whose broker's copy is the
// fixtures' first case's blocker.
func raisedFixture(t *testing.T) (RaiseBlockerInput, verify.Blocker, string) {
	t.Helper()
	c := readFixtures(t).Cases[0]
	in := RaiseBlockerInput{
		SessionID: "s1", Question: c.Blocker.Question, Options: c.Blocker.Options, HoldsUp: c.Blocker.HoldsUp,
		Level: Level(c.Blocker.Level), Deadline: testNow.Add(time.Hour),
		Kind: "deploy", Repo: "acme/shop",
	}
	for _, ev := range c.Blocker.Evidence {
		seen, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		if err != nil {
			t.Fatal(err)
		}
		in.Evidence = append(in.Evidence, EvidenceInput{SeenAt: seen, Text: ev.Text, Source: ev.Source})
	}
	return in, c.Blocker, c.BlockerID
}

// raisingBroker is a fake broker that records the blocker raise_blocker is
// given, and answers each wait_for_answer call with the next of answers.
func raisingBroker(t *testing.T, id string, copyOf verify.Blocker, answers ...map[string]any) (*fakeBroker, *atomic.Int32) {
	t.Helper()
	f := newFakeBroker(t)
	f.handle("raise_blocker", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		var args struct{ Kind, Repo *string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			t.Errorf("arguments: %v", err)
		}
		if args.Kind == nil || *args.Kind != "deploy" || args.Repo == nil || *args.Repo != "acme/shop" {
			t.Errorf("raise_blocker was sent kind and repo in %s", req.Params.Arguments)
		}
		return map[string]any{"blocker_id": id}, nil
	})
	var waits atomic.Int32
	f.handle("wait_for_answer", func(context.Context, *mcp.CallToolRequest) (any, error) {
		n := int(waits.Add(1)) - 1
		out := map[string]any{"blocker_id": id, "state": "pending", "blocker": copyOf}
		if n < len(answers) {
			for k, v := range answers[n] {
				out[k] = v
			}
		}
		return out, nil
	})
	return f, &waits
}

// An agent raises a blocker, the SDK checks the broker's copy against what
// was raised, and the answer is checked against that copy.
func TestRaiseThenWait(t *testing.T) {
	in, copyOf, id := raisedFixture(t)
	good := readFixtures(t).Cases[0].Answer
	f, waits := raisingBroker(t, id, copyOf, nil, nil, map[string]any{"state": "answered", "answer": good})
	c, _ := connectFake(t, f, testNow)
	b, err := c.RaiseBlocker(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != id || b.Copy.Fingerprint != copyOf.Fingerprint || b.Raised.Question != in.Question {
		t.Fatalf("RaiseBlocker = %+v", b)
	}
	v, err := c.WaitForAnswer(t.Context(), b)
	if err != nil || v.Option != "deploy" || v.Signature != good.Signature {
		t.Errorf("WaitForAnswer = %+v, %v", v, err)
	}
	if waits.Load() != 3 {
		t.Errorf("%d wait_for_answer calls, want 3: the copy, one pending, the answer", waits.Load())
	}
}

// A state the schema does not name is ErrProtocol, and a pending wait that
// comes back at once is not asked again at once.
func TestWaitPacesAndRefusesUnknownStates(t *testing.T) {
	in, copyOf, id := raisedFixture(t)
	f, waits := raisingBroker(t, id, copyOf, nil, nil, nil, map[string]any{"state": "maybe"})
	c, paused := connectFake(t, f, testNow)
	b, err := c.RaiseBlocker(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.WaitForAnswer(t.Context(), b); !errors.Is(err, ErrProtocol) {
		t.Errorf("WaitForAnswer: %v, want ErrProtocol", err)
	}
	if waits.Load() != 4 || len(*paused) != 2 {
		t.Errorf("%d waits with %d pauses, want 4 with 2", waits.Load(), len(*paused))
	}
}

// A broker whose copy of the blocker is not what the agent raised is
// refused at once.
func TestRaiseRefusesACopyThatIsNotWhatWasRaised(t *testing.T) {
	in, copyOf, id := raisedFixture(t)
	in.Question = "Something else?"
	f, _ := raisingBroker(t, id, copyOf)
	c, _ := connectFake(t, f, testNow)
	b, err := c.RaiseBlocker(t.Context(), in)
	if !errors.Is(err, verify.ErrChangedBlocker) || b.ID != id {
		t.Errorf("RaiseBlocker = %+v, %v; want the id and ErrChangedBlocker", b, err)
	}
}

// A broker that forges an answer, swaps the blocker's copy to fit it, or
// sends an expired one never gets it to the agent.
func TestForgedAnswersNeverReachTheAgent(t *testing.T) {
	fx := readFixtures(t)
	byName := map[string]int{}
	for i, c := range fx.Cases {
		byName[c.Name] = i
	}
	in, copyOf, id := raisedFixture(t)
	for _, tc := range []struct {
		name   string
		answer map[string]any
		now    time.Time
		want   error
	}{
		{"one bit of the signature flipped", map[string]any{"state": "answered",
			"answer": fx.Cases[byName["forged: one bit of the signature flipped"]].Answer}, testNow, verify.ErrBadSignature},
		{"signed by a key that is not trusted", map[string]any{"state": "answered",
			"answer": fx.Cases[byName["forged: signed by a key that is not trusted"]].Answer}, testNow, verify.ErrUnknownKey},
		{"an answer to changed evidence, with the copy swapped to fit", func() map[string]any {
			c := fx.Cases[byName["changed evidence: the token's fingerprint rewritten to match"]]
			return map[string]any{"state": "answered", "answer": c.Answer, "blocker": c.Blocker}
		}(), testNow, verify.ErrChangedBlocker},
		{"a manager agent at level D, with the copy swapped to level D", func() map[string]any {
			c := fx.Cases[byName["level: signed for a manager agent at level D, which only a person may answer"]]
			return map[string]any{"state": "answered", "answer": c.Answer, "blocker": c.Blocker}
		}(), testNow, verify.ErrChangedBlocker},
		{"the good answer, after it expired", map[string]any{"state": "answered", "answer": fx.Cases[0].Answer},
			testNow.Add(48 * time.Hour), verify.ErrExpired},
		{"answered with no answer", map[string]any{"state": "answered"}, testNow, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := raisingBroker(t, id, copyOf, nil, tc.answer)
			c, _ := connectFake(t, f, tc.now)
			b, err := c.RaiseBlocker(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			v, err := c.WaitForAnswer(t.Context(), b)
			if !errors.Is(err, tc.want) || v != (verify.Verified{}) {
				t.Errorf("WaitForAnswer = %+v, %v; want nothing and %v", v, err, tc.want)
			}
		})
	}
}

func TestWaitForAnExpiredBlocker(t *testing.T) {
	in, copyOf, id := raisedFixture(t)
	f, _ := raisingBroker(t, id, copyOf, nil, map[string]any{"state": "expired"})
	c, _ := connectFake(t, f, testNow)
	b, err := c.RaiseBlocker(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.WaitForAnswer(t.Context(), b); !errors.Is(err, ErrBlockerExpired) {
		t.Errorf("WaitForAnswer: %v, want ErrBlockerExpired", err)
	}
}
