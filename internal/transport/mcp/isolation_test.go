package mcptransport

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// An agent of one customer reaches nothing of another's through any tool,
// even as an agent and an owner of the same names there with the ids of the
// other's session, blocker and lease. The test calls every tool there is,
// so a new one has to say here what it answers.
func TestNoToolReachesAnotherCustomer(t *testing.T) {
	const mark = "zebra"
	store, clock, keys := memory.New(), &fakeClock{now: t0}, testKeys(t)
	opts := ServerOptions{Version: "test", Log: store, Keys: keys, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3,
		SubscribeWait: 20 * time.Millisecond, AnswerWait: 20 * time.Millisecond}
	theirs := Caller{Customer: "globex", Agent: "build-bot", Owner: "platform-team"}
	ts := newToolSet(opts)
	reg, err := callAs(t, ts.register(), &theirs, registerIn{Label: mark})
	if err != nil {
		t.Fatal(err)
	}
	in := raiseInput(reg.SessionID, t0)
	in.Question = "Shall the " + mark + " ship?"
	raised, err := callAs(t, ts.raiseBlocker(), &theirs, in)
	if err != nil {
		t.Fatal(err)
	}
	held, err := callAs(t, ts.requestLease(), &theirs, requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: mark, Command: "make " + mark})
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Head(t.Context(), "globex")
	if err != nil {
		t.Fatal(err)
	}

	ours := theirs
	ours.Customer = "acme"
	client := connectSubscriberWith(t, opts, &ours)
	// The tools that name no thing work, on acme's own log alone.
	own := map[string]map[string]any{"register": {"label": "ours"}, "subscribe": {"kinds": []string{"agent", "blocker", "answer", "lease"}}}
	// Those that name one of globex's things are refused. A manager agent,
	// whom the tool answer is for, is in TestAnswerToolRefuses.
	evidence := []map[string]any{{"text": "tests pass", "seen_at": timestamp(t0)}}
	named := map[string]map[string]any{
		"heartbeat": {"session_id": reg.SessionID},
		"raise_blocker": {"session_id": reg.SessionID, "question": "Ship?", "options": []string{"yes", "no"}, "holds_up": "the release",
			"level": "A", "evidence": evidence},
		"wait_for_answer": {"blocker_id": raised.BlockerID},
		"answer":          {"blocker_id": raised.BlockerID, "option": "yes", "reason": "x"},
		"request_lease":   {"session_id": reg.SessionID, "kind": "test", "repo": "shop", "command": "make"},
		"release":         {"lease_id": held.LeaseID},
	}
	tools, err := client.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		args, works := own[tool.Name]
		if !works {
			if args = named[tool.Name]; args == nil {
				t.Errorf("the tool %s is not in this test: say what it answers about another customer", tool.Name)
				continue
			}
		}
		res, err := client.cs.CallTool(t.Context(), &mcp.CallToolParams{Meta: mcp.Meta{"progressToken": tool.Name}, Name: tool.Name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		t.Logf("%s: %.200s", tool.Name, text(res))
		if works == res.IsError {
			t.Errorf("%s = %s, want it to work %v", tool.Name, text(res), works)
		}
		out, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), mark) || strings.Contains(string(out), "globex") {
			t.Errorf("%s shows the other customer's: %s", tool.Name, out)
		}
		if strings.Contains(text(res), "validating") {
			t.Errorf("%s was refused for its form, which tests nothing: %s", tool.Name, text(res))
		}
	}
	for len(client.progress) > 0 {
		if p := <-client.progress; strings.Contains(p.Message, mark) || strings.Contains(p.Message, reg.SessionID) {
			t.Errorf("subscribe sent the other customer's event: %s", p.Message)
		}
	}
	after, err := store.Head(t.Context(), "globex")
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the other customer's log went from %d to %d", before.Seq, after.Seq)
	}
}
