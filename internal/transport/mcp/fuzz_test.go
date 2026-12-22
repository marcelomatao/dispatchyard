package mcptransport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/mask"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The tools FuzzTools calls, by the fuzzer's index.
var fuzzToolNames = []string{"register", "heartbeat", "raise_blocker", "subscribe", "wait_for_answer", "answer"}

// The agents of FuzzTools, all of acme: fuzz-bot makes the call under
// test; other-bot raised a blocker fuzz-bot may answer; mgr-bot answered
// one of fuzz-bot's.
var (
	fuzzBot  = Caller{Customer: "acme", Agent: "fuzz-bot", Owner: "ops"}
	otherBot = Caller{Customer: "acme", Agent: "other-bot", Owner: "ops"}
	mgrBot   = Caller{Customer: "acme", Agent: "mgr-bot", Owner: "ops"}
)

// setupMark is in the text of every blocker and answer the setup makes,
// which only the agents that raised them, and the managers that answer
// them, may read.
const setupMark = "SETUP-SEALED-MARK"

// fuzzBroker is a broker on a fresh log, reached through an MCP client
// session on an in-memory transport, whose every tool call comes from the
// caller and token set last with as.
type fuzzBroker struct {
	store   *memory.Store
	keys    *sealing.Keyring
	trusted *answer.Keys
	clock   *fakeClock
	cs      *mcp.ClientSession

	mu       sync.Mutex
	caller   *Caller
	token    *AgentToken
	progress []string // the messages of the progress notifications received

	// The ids the setup made, which a call's arguments name with
	// placeholders (see args).
	session, own, answered, other string
}

// fuzzKeys are the keys FuzzTools brokers seal and sign with.
type fuzzKeys struct {
	keyring *sealing.Keyring
	signer  *answer.Signer
	trusted *answer.Keys
}

func newFuzzKeys(f *testing.F) fuzzKeys {
	f.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(f.TempDir(), "master.key"))
	if err != nil {
		f.Fatal(err)
	}
	seed := sha256.Sum256([]byte("dispatchyard TEST ONLY fuzz answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		f.Fatal(err)
	}
	trusted, err := answer.NewKeys(signer.PublicKey())
	if err != nil {
		f.Fatal(err)
	}
	return fuzzKeys{keyring: sealing.NewKeyring(m, sealing.NewMemoryKeyStore()), signer: signer, trusted: trusted}
}

// newFuzzBroker starts a broker on a fresh log with the setup's sessions,
// blockers, delegations and answer, made through its tools.
func newFuzzBroker(t *testing.T, k fuzzKeys) *fuzzBroker {
	t.Helper()
	b := &fuzzBroker{store: memory.New(), keys: k.keyring, trusted: k.trusted, clock: &fakeClock{now: t0}}
	srv, err := NewServer(ServerOptions{
		Version: "fuzz", Log: b.store, Clock: b.clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3,
		Keys: k.keyring, Signer: k.signer, SubscribeWait: time.Millisecond, AnswerWait: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.AddReceivingMiddleware(b.withCaller)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.cs, err = mcp.NewClient(&mcp.Implementation{Name: "fuzz-agent", Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.progress = append(b.progress, req.Params.Message)
		},
	}).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = b.cs.Close()
		_ = ss.Wait()
	})
	b.setUp(t)
	return b
}

// withCaller hands each tool call the caller set with as, as the HTTPS
// transport hands it the caller its guard checked (see withCheckedCall).
func (b *fuzzBroker) withCaller(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok {
			b.mu.Lock()
			caller, token := b.caller, b.token
			b.mu.Unlock()
			header := http.Header{}
			if caller != nil {
				h := withCheckedCall(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { header = r.Header }),
					func(*http.Request) (Caller, *AgentToken, bool) { return *caller, token, true })
				r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://dy.example.test/mcp", nil)
				if err != nil {
					return nil, err
				}
				h.ServeHTTP(nil, r)
			}
			if call.Extra == nil {
				call.Extra = &mcp.RequestExtra{}
			}
			call.Extra.Header = header
		}
		return next(ctx, method, req)
	}
}

// as makes the next calls come from c, with token tok (none when nil), or
// from no checked caller when c is nil.
func (b *fuzzBroker) as(c *Caller, tok *AgentToken) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.caller, b.token = c, tok
}

// fuzzToken is the agent token c calls with.
func fuzzToken(c Caller) *AgentToken {
	return &AgentToken{Issuer: "https://as.example.test", ClientID: string(c.Customer) + "-" + c.Agent,
		IssuedAt: t0.Add(-time.Minute)}
}

// call calls tool with args and returns its structured content decoded
// into out, failing on any error.
func (b *fuzzBroker) call(t *testing.T, tool string, args map[string]any, out any) {
	t.Helper()
	res, err := b.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("setup: %s: %v", tool, err)
	}
	if res.IsError {
		t.Fatalf("setup: %s: %s", tool, text(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

func (b *fuzzBroker) setUp(t *testing.T) {
	t.Helper()
	raise := func(session, question string) string {
		var out raiseBlockerOut
		b.call(t, "raise_blocker", map[string]any{
			"session_id": session, "question": question + " " + setupMark, "holds_up": "the release",
			"level": "C", "options": []string{"yes", "no"},
			"evidence": []map[string]any{{"seen_at": timestamp(t0), "text": "tests pass " + setupMark}},
		}, &out)
		return out.BlockerID
	}
	var reg registerOut
	tok := fuzzToken(otherBot)
	b.as(&otherBot, tok)
	b.call(t, "register", map[string]any{"label": "other"}, &reg)
	b.other = raise(reg.SessionID, "Merge it?")
	b.as(&fuzzBot, fuzzToken(fuzzBot))
	b.call(t, "register", map[string]any{"label": "fuzz"}, &reg)
	b.session = reg.SessionID
	b.own = raise(b.session, "Deploy it?")
	b.answered = raise(b.session, "Tag it?")

	delegations := delegation.NewService(b.store, delegation.Options{Clock: b.clock.Now,
		Registered: func(eventlog.CustomerID, string) bool { return true }})
	admin := role.NewIdentity("root@example.com", 0, role.Admin)
	for _, d := range []struct {
		manager Caller
		agent   string
	}{{fuzzBot, otherBot.Agent}, {mgrBot, fuzzBot.Agent}} {
		if _, err := delegations.Delegate(t.Context(), admin, delegation.Request{
			Customer: d.manager.Customer, Agent: d.manager.Agent, MaxLevel: blocker.LevelC,
			Scope: delegation.Scope{Agents: []string{d.agent}}, ExpiresAt: t0.Add(24 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	b.as(&mgrBot, fuzzToken(mgrBot))
	var ans answerOut
	b.call(t, "answer", map[string]any{"blocker_id": b.answered, "option": "yes",
		"text": "go ahead " + setupMark, "reason": "tests pass " + setupMark}, &ans)
}

// args returns raw with its placeholders replaced by the setup's ids:
// $SESSION, fuzz-bot's session; $BLOCKER, its open blocker; $ANSWERED, its
// answered blocker; $OTHER, other-bot's blocker, which fuzz-bot may
// answer.
func (b *fuzzBroker) args(raw []byte) []byte {
	return []byte(strings.NewReplacer("$SESSION", b.session, "$BLOCKER", b.own, "$ANSWERED", b.answered,
		"$OTHER", b.other).Replace(string(raw)))
}

// fuzzSeed is one call FuzzTools starts from.
type fuzzSeed struct {
	tool  string
	args  string
	after string // the _meta position subscribe resumes after, as JSON; "" for none
	mode  uint8
}

// The modes of a FuzzTools call.
const (
	modeNoToken         = 1 << iota // the caller has no agent token, as on the local socket
	modeNoCaller                    // no transport vouched for the caller
	modeNoProgressToken             // the call has no progress token
)

var fuzzSeeds = []fuzzSeed{
	{"register", `{}`, "", 0},
	{"register", `{"label":"release 1.2"}`, "", modeNoToken},
	{"register", `{"label":""}`, "", 0},
	{"register", `{"label":"` + strings.Repeat("é", 129) + `"}`, "", 0},
	{"register", `{"label":"\u0000\u001b[31m\u202e\ud800"}`, "", 0},
	{"register", "{\"label\":\"bad \xff\xfe utf-8\"}", "", 0},
	{"register", `{"label":1e400}`, "", 0},
	{"register", `{"label":"x","label":"y"}`, "", 0},
	{"register", `{"extra":1}`, "", 0},
	{"register", `null`, "", 0},
	{"register", `[]`, "", 0},
	{"register", `"label"`, "", 0},
	{"register", `{"label":` + strings.Repeat("[", 990) + strings.Repeat("]", 990) + `}`, "", 0},
	{"register", `{"label":` + strings.Repeat("[", 2000) + strings.Repeat("]", 2000) + `}`, "", 0},
	{"register", `{}`, "", modeNoCaller},
	{"heartbeat", `{"session_id":"$SESSION","doing":"testing"}`, "", 0},
	{"heartbeat", `{"session_id":"$SESSION"}`, "", modeNoToken},
	{"heartbeat", `{"session_id":"nope"}`, "", 0},
	{"heartbeat", `{"session_id":"../$SESSION"}`, "", 0},
	{"heartbeat", `{"session_id":"$SESSION","doing":"` + strings.Repeat("x", 201) + `"}`, "", 0},
	{"heartbeat", `{"session_id":"` + strings.Repeat("a", 129) + `"}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"Ship it?","holds_up":"the release","level":"C",` +
		`"options":["yes","no"],"evidence":[{"seen_at":"2026-12-18T08:59:00Z","text":"tests pass","source":"ci"}],` +
		`"deadline":"2026-12-19T09:00:00Z"}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"use password=FAKEfuzzPassw0rd?","holds_up":"x","level":"D"}`,
		"", modeNoToken},
	{"raise_blocker", `{"session_id":"$SESSION","question":"q","holds_up":"x","level":"C",` +
		`"options":["ghp_FAKEexample000000000000000000000000X","ghp_FAKEexample111111111111111111111111X"]}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"q","holds_up":"x","level":"C",` +
		`"evidence":[{"seen_at":"0000-01-01T00:00:00+00:01","text":"t"}]}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"q","holds_up":"x","level":"C",` +
		`"evidence":[{"seen_at":"2026-12-18T09:01:00.000000001Z","text":"t"}]}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"q","holds_up":"x","level":"C","deadline":"9999-12-31T23:59:59Z"}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"` + strings.Repeat("é", 2000) + `","holds_up":"` +
		strings.Repeat("\u0000", 1000) + `","level":"A"}`, "", 0},
	{"raise_blocker", `{"session_id":"$SESSION","question":"q","holds_up":"x","level":"E"}`, "", 0},
	{"raise_blocker", `{"session_id":"nope","question":"q","holds_up":"x","level":"C"}`, "", 0},
	{"subscribe", `{"kinds":["blocker"]}`, `0`, 0},
	{"subscribe", `{"kinds":["agent","blocker","answer"]}`, `"0"`, modeNoToken},
	{"subscribe", `{"kinds":["answer"]}`, ``, 0},
	{"subscribe", `{"kinds":["blocker"]}`, `0`, modeNoProgressToken},
	{"subscribe", `{"kinds":["blocker","blocker"]}`, `0`, 0},
	{"subscribe", `{"kinds":[]}`, `0`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `-1`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `3.5`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `1e20`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `1e400`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `9007199254740993`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `"18446744073709551615"`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `"01"`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `true`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `{"a":[]}`, 0},
	{"subscribe", `{"kinds":["agent"]}`, `null`, 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","output_version":"v2"}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED"}`, "", modeNoToken},
	{"wait_for_answer", `{"blocker_id":"$BLOCKER","timeout_seconds":1}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$OTHER","output_version":"v2"}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"nope"}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","timeout_seconds":0}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","timeout_seconds":3601}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","timeout_seconds":1e308}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","timeout_seconds":1.5}`, "", 0},
	{"wait_for_answer", `{"blocker_id":"$ANSWERED","output_version":"v3"}`, "", 0},
	{"answer", `{"blocker_id":"$OTHER","option":"yes","reason":"tests pass"}`, "", 0},
	{"answer", `{"blocker_id":"$OTHER","text":"go, password=FAKEfuzzPassw0rd","reason":"r"}`, "", 0},
	{"answer", `{"blocker_id":"$OTHER","option":"maybe","reason":"r"}`, "", 0},
	{"answer", `{"blocker_id":"$OTHER","option":"yes","reason":"r"}`, "", modeNoToken},
	{"answer", `{"blocker_id":"$BLOCKER","option":"yes","reason":"r"}`, "", 0},
	{"answer", `{"blocker_id":"$ANSWERED","option":"yes","reason":"r"}`, "", 0},
	{"answer", `{"blocker_id":"$OTHER","option":"yes","reason":"` + strings.Repeat("x", 2001) + `"}`, "", 0},
}

// Whatever arguments an agent sends a tool, through the same SDK path the
// transports use, the broker answers with a result or a tool error, never
// a protocol error or a crash; it records only masked blockers, with their
// text sealed; it sends no subscriber sealed content; and every answer it
// returns or records verifies against its blocker.
func FuzzTools(f *testing.F) {
	for _, s := range fuzzSeeds {
		i := slicesIndex(fuzzToolNames, s.tool)
		if i < 0 {
			f.Fatalf("no tool %s", s.tool)
		}
		f.Add(uint8(i), []byte(s.args), []byte(s.after), s.mode)
	}
	keys := newFuzzKeys(f)
	f.Fuzz(func(t *testing.T, which uint8, args, after []byte, mode uint8) {
		if !json.Valid(args) || (len(after) > 0 && !json.Valid(after)) {
			return // a client cannot send it
		}
		b := newFuzzBroker(t, keys)
		args = b.args(args)
		tool := fuzzToolNames[int(which)%len(fuzzToolNames)]
		switch {
		case mode&modeNoCaller != 0:
			b.as(nil, nil)
		case mode&modeNoToken != 0:
			b.as(&fuzzBot, nil)
		default:
			b.as(&fuzzBot, fuzzToken(fuzzBot))
		}
		params := &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)}
		if len(after) > 0 {
			params.Meta = mcp.Meta{metaAfter: json.RawMessage(after)}
		}
		if mode&modeNoProgressToken == 0 {
			params.SetProgressToken("fuzz")
		}
		res, err := b.cs.CallTool(t.Context(), params)
		switch {
		case err != nil && (len(after) > 0 || jsonDepth(args) > sdkMaxDepth):
			// A _meta the JSON-RPC layer cannot read is refused there, and
			// a message nested deeper than the SDK reads ends the
			// sender's own connection.
		case err != nil:
			t.Fatalf("%s(%s): a protocol error: %v", tool, short(args), err)
		case res.IsError:
			if res.StructuredContent != nil || text(res) == "" {
				t.Fatalf("%s(%s): an error with structured content or no text: %+v", tool, short(args), res)
			}
		default:
			b.checkResult(t, tool, res)
		}
		b.checkLog(t)
		b.checkProgress(t)
	})
}

// sdkMaxDepth is how deep the MCP SDK reads nested JSON.
const sdkMaxDepth = 1000

// jsonDepth returns how deep arrays and objects nest in the JSON b.
func jsonDepth(b []byte) int {
	depth, most, inString, escaped := 0, 0, false, false
	for _, c := range b {
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
		case c == '[' || c == '{':
			depth++
			most = max(most, depth)
		case c == ']' || c == '}':
			depth--
		}
	}
	return most
}

// short returns b cut to a length a failure message can show.
func short(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "..."
	}
	return string(b)
}

func slicesIndex(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

// checkResult checks a tool's successful result: an answer that
// wait_for_answer returns verifies against its blocker.
func (b *fuzzBroker) checkResult(t *testing.T, tool string, res *mcp.CallToolResult) {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil || !bytes.HasPrefix(raw, []byte("{")) {
		t.Fatalf("%s: the result is not a JSON object: %s, %v", tool, raw, err)
	}
	if tool != "wait_for_answer" {
		return
	}
	var out waitForAnswerOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("wait_for_answer: the result does not decode: %v\n%s", err, raw)
	}
	if out.Answer == nil {
		return
	}
	a, err := answer.ParseWire(*out.Answer)
	if err != nil {
		t.Fatalf("wait_for_answer: the answer does not parse: %v", err)
	}
	blk := b.blocker(t, out.BlockerID)
	if out.Blocker != nil {
		if blk, err = answer.ParseBlockerWire(out.BlockerID, *out.Blocker); err != nil {
			t.Fatalf("wait_for_answer: the blocker does not parse: %v", err)
		}
	}
	if err := answer.Verify(a, blk, b.clock.Now(), b.trusted); err != nil {
		t.Fatalf("wait_for_answer: the answer does not verify: %v", err)
	}
}

// blocker returns blocker id as the log records it.
func (b *fuzzBroker) blocker(t *testing.T, id string) blocker.Blocker {
	t.Helper()
	for _, e := range b.events(t) {
		if e.Type == blocker.RaisedType && e.Subject == id {
			blk, err := blocker.Open(t.Context(), b.keys, "acme", e)
			if err != nil {
				t.Fatalf("open blocker %s: %v", id, err)
			}
			return blk
		}
	}
	t.Fatalf("no blocker %s in the log", id)
	return blocker.Blocker{}
}

func (b *fuzzBroker) events(t *testing.T) []eventlog.Event {
	t.Helper()
	var out []eventlog.Event
	for from := uint64(1); ; {
		page, err := b.store.Read(t.Context(), "acme", from, 1000)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, page...)
		if len(page) < 1000 {
			return out
		}
		from += uint64(len(page))
	}
}

// raisedClearFields are the fields a raised blocker's event holds in
// clear; the rest is sealed.
var raisedClearFields = []string{"blocker_id", "session_id", "agent", "level", "deadline", "evidence_seen_at", "sealed"}

// checkLog checks every blocker and answer in the log: a blocker's text is
// masked and sealed, and an answer verifies against its blocker.
func (b *fuzzBroker) checkLog(t *testing.T) {
	t.Helper()
	blockers := map[string]blocker.Blocker{}
	for _, e := range b.events(t) {
		switch e.Type {
		case blocker.RaisedType:
			var clearData map[string]json.RawMessage
			if err := json.Unmarshal(e.Data, &clearData); err != nil {
				t.Fatalf("a raised event's data does not decode: %v", err)
			}
			for k := range clearData {
				if slicesIndex(raisedClearFields, k) < 0 {
					t.Fatalf("a raised event holds %q in clear: %s", k, e.Data)
				}
			}
			if bytes.Contains(e.Data, []byte(setupMark)) {
				t.Fatalf("a raised event holds the setup's text in clear: %s", e.Data)
			}
			blk, err := blocker.Open(t.Context(), b.keys, "acme", e)
			if err != nil {
				t.Fatalf("open blocker %s: %v", e.Subject, err)
			}
			text := append([]string{blk.Question, blk.HoldsUp}, blk.Options...)
			for _, ev := range blk.Evidence {
				text = append(text, ev.Text, ev.Source)
			}
			for _, s := range text {
				if mask.Mask(s) != s {
					t.Fatalf("blocker %s holds unmasked text %q", blk.ID, s)
				}
			}
			blockers[blk.ID] = blk
		case answer.RecordedType:
			if bytes.Contains(e.Data, []byte(setupMark)) {
				t.Fatalf("an answer event holds the setup's text in clear: %s", e.Data)
			}
			rec, err := answer.Open(t.Context(), b.keys, "acme", e)
			if err != nil {
				t.Fatalf("open the answer to %s: %v", e.Subject, err)
			}
			if err := answer.Verify(rec.Answer, blockers[e.Subject], b.clock.Now(), b.trusted); err != nil {
				t.Fatalf("the recorded answer to %s does not verify: %v", e.Subject, err)
			}
		}
	}
}

// deliveredDataFields are the data fields subscribers may receive, by the
// kind of event.
var deliveredDataFields = map[string][]string{
	"agent":   {"session_id", "agent", "label", "heartbeat_seconds", "stale_at", "doing"},
	"blocker": {"blocker_id", "session_id", "agent", "level", "deadline"},
	"answer":  {},
}

// checkProgress checks the events subscribe delivered: each carries only
// the data its kind allows, and none the setup's sealed text.
func (b *fuzzBroker) checkProgress(t *testing.T) {
	t.Helper()
	b.mu.Lock()
	progress := append([]string(nil), b.progress...)
	b.mu.Unlock()
	for _, msg := range progress {
		if strings.Contains(msg, setupMark) {
			t.Fatalf("subscribe delivered sealed text: %s", msg)
		}
		var d struct {
			Kind string                     `json:"kind"`
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(msg), &d); err != nil {
			t.Fatalf("subscribe delivered %q: %v", msg, err)
		}
		allowed, ok := deliveredDataFields[d.Kind]
		if !ok {
			t.Fatalf("subscribe delivered an event of kind %q", d.Kind)
		}
		for k := range d.Data {
			if slicesIndex(allowed, k) < 0 {
				t.Fatalf("subscribe delivered %q in a %s event: %s", k, d.Kind, msg)
			}
		}
	}
}
