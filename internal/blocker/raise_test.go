package blocker_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const (
	alice eventlog.CustomerID = "alice"
	bob   eventlog.CustomerID = "bob"
)

var (
	now    = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	caller = blocker.Caller{Agent: "builder-1", Customer: alice}
)

// The keyring is what the broker seals and opens blockers with.
var (
	_ blocker.Sealer = (*sealing.Keyring)(nil)
	_ blocker.Opener = (*sealing.Keyring)(nil)
)

func ptr(s string) *string { return &s }

func newKeyring(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

func newIntake(t *testing.T) (*blocker.Intake, *sealing.Keyring) {
	t.Helper()
	k := newKeyring(t)
	return blocker.NewIntake(k, func() time.Time { return now }), k
}

func input() blocker.Input {
	return blocker.Input{
		SessionID: "sess_01",
		Question:  "Which database should the migration target?",
		Options:   []string{"postgres", "sqlite"},
		HoldsUp:   "the schema migration step",
		Evidence: []blocker.EvidenceInput{
			{SeenAt: "2026-12-18T09:58:00Z", Text: "two configs disagree", Source: ptr("config.yaml")},
			{SeenAt: "2026-12-18T10:59:30+01:00", Text: "the old one is still read"},
		},
		Level:    "C",
		Deadline: ptr("2026-12-18T12:00:00+01:00"),
	}
}

func raise(t *testing.T, in *blocker.Intake, inp blocker.Input) (blocker.Blocker, eventlog.Event) {
	t.Helper()
	b, e, err := in.Raise(t.Context(), caller, inp)
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	return b, e
}

func TestRaiseRecordsAnEventThatReadsBack(t *testing.T) {
	in, k := newIntake(t)
	ctx := t.Context()
	got, e := raise(t, in, input())

	want := blocker.Blocker{
		ID: got.ID, Customer: alice, Agent: "builder-1", SessionID: "sess_01",
		Level: blocker.LevelC, RaisedAt: now, Deadline: time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
		Question: "Which database should the migration target?",
		Options:  []string{"postgres", "sqlite"},
		HoldsUp:  "the schema migration step",
		Evidence: []blocker.Evidence{
			{SeenAt: time.Date(2026, 12, 18, 9, 58, 0, 0, time.UTC), Text: "two configs disagree", Source: "config.yaml"},
			{SeenAt: time.Date(2026, 12, 18, 9, 59, 30, 0, time.UTC), Text: "the old one is still read"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("raised blocker:\n got %+v\nwant %+v", got, want)
	}
	if !strings.HasPrefix(got.ID, "blk_") || len(got.ID) > blocker.MaxSessionIDLen {
		t.Errorf("blocker id %q", got.ID)
	}

	if e.Type != blocker.RaisedType || e.Subject != got.ID || e.Customer != alice ||
		e.Actor != "agent:builder-1" || !e.Time.Equal(now) || e.SchemaVersion != 1 {
		t.Errorf("event fields: %+v", e)
	}
	if err := e.Validate(); err != nil {
		t.Fatalf("the event does not validate: %v", err)
	}

	// It goes in the log and comes back out the same.
	store := memory.New()
	if err := store.Append(ctx, eventlog.Anchor{}, []eventlog.Event{e.Seal(eventlog.Anchor{})}); err != nil {
		t.Fatalf("append: %v", err)
	}
	stored, err := store.Read(ctx, alice, 1, 10)
	if err != nil || len(stored) != 1 {
		t.Fatalf("read: %v, %d events", err, len(stored))
	}
	back, err := blocker.Open(ctx, k, alice, stored[0])
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !reflect.DeepEqual(back, want) {
		t.Errorf("read back:\n got %+v\nwant %+v", back, want)
	}
}

func TestRaiseWithOnlyTheRequiredFields(t *testing.T) {
	in, k := newIntake(t)
	got, e := raise(t, in, blocker.Input{SessionID: "s", Question: "q?", HoldsUp: "h", Level: "D"})
	back, err := blocker.Open(t.Context(), k, alice, e)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, got) || back.Options != nil || back.Evidence != nil || !back.Deadline.IsZero() {
		t.Errorf("read back %+v, raised %+v", back, got)
	}
}

// A blocker's kind and repository read back, sealed: the event's clear part
// holds neither.
func TestRaiseSealsTheKindAndRepo(t *testing.T) {
	in, k := newIntake(t)
	inp := input()
	inp.Kind, inp.Repo = ptr("retry-flaky-test"), ptr("acme/shop")
	_, e := raise(t, in, inp)
	back, err := blocker.Open(t.Context(), k, alice, e)
	if err != nil || back.Kind != "retry-flaky-test" || back.Repo != "acme/shop" {
		t.Errorf("read back kind %q, repo %q, %v", back.Kind, back.Repo, err)
	}
	if s := string(e.Data); strings.Contains(s, "retry-flaky") || strings.Contains(s, "acme/shop") || strings.Contains(s, `"kind"`) {
		t.Errorf("the event holds the kind or repo in clear: %s", s)
	}
	for name, bad := range map[string][2]*string{
		"an empty kind": {ptr(""), nil}, "a kind with a space": {ptr("a b"), nil}, "an upper-case kind": {ptr("Retry"), nil},
		"a long kind":   {ptr(strings.Repeat("a", blocker.MaxKindLen+1)), nil},
		"an empty repo": {nil, ptr("")}, "a long repo": {nil, ptr(strings.Repeat("a", blocker.MaxRepoLen+1))},
	} {
		inp.Kind, inp.Repo = bad[0], bad[1]
		if _, _, err := in.Raise(t.Context(), caller, inp); !errors.Is(err, blocker.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestRaiseGivesEachBlockerItsOwnID(t *testing.T) {
	in, _ := newIntake(t)
	a, ea := raise(t, in, input())
	b, eb := raise(t, in, input())
	if a.ID == b.ID || ea.ID == eb.ID {
		t.Errorf("two blockers share ids: %q %q, events %q %q", a.ID, b.ID, ea.ID, eb.ID)
	}
}

func TestRaiseRefuses(t *testing.T) {
	in, _ := newIntake(t)
	bad := input()
	bad.Level = "E"
	cases := []struct {
		name   string
		caller blocker.Caller
		input  blocker.Input
	}{
		{"an invalid input", caller, bad},
		{"a caller with no agent", blocker.Caller{Customer: alice}, input()},
		{"a caller with no customer", blocker.Caller{Agent: "builder-1"}, input()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := in.Raise(t.Context(), tc.caller, tc.input); !errors.Is(err, blocker.ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

// Two options that differ only in a secret read the same once masked, and
// whoever answers could not tell them apart.
func TestRaiseRefusesOptionsTheMaskMakesAlike(t *testing.T) {
	in, _ := newIntake(t)
	inp := input()
	inp.Options = []string{"use ghp_FAKEexample000000000000000000000000X", "use ghp_FAKEexample111111111111111111111111X"}
	if _, _, err := in.Raise(t.Context(), caller, inp); !errors.Is(err, blocker.ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

// fill returns an input with every field at its limit, written in r.
func fill(r string) blocker.Input {
	rep := func(n int) string { return strings.Repeat(r, n) }
	inp := blocker.Input{
		SessionID: strings.Repeat("s", blocker.MaxSessionIDLen),
		Question:  rep(blocker.MaxQuestionLen),
		HoldsUp:   rep(blocker.MaxHoldsUpLen),
		Level:     "D",
		Deadline:  ptr(now.Add(time.Hour).Format(time.RFC3339)),
	}
	for i := range blocker.MaxOptions {
		inp.Options = append(inp.Options, string(rune('0'+i))+rep(blocker.MaxOptionLen-1))
	}
	for range blocker.MaxEvidence {
		inp.Evidence = append(inp.Evidence, blocker.EvidenceInput{
			SeenAt: now.Format(time.RFC3339), Text: rep(blocker.MaxEvidenceTextLen), Source: ptr(rep(blocker.MaxSourceLen)),
		})
	}
	return inp
}

// Plain text at every limit fits in one event; text of four-byte characters
// at every limit is over the log's limit for one event and is refused.
func TestRaiseAtEveryLimit(t *testing.T) {
	in, _ := newIntake(t)
	_, e, err := in.Raise(t.Context(), caller, fill("x"))
	if err != nil {
		t.Fatalf("plain text at every limit: %v", err)
	}
	if err := e.Validate(); err != nil {
		t.Errorf("plain text at every limit: %v", err)
	}
	if _, _, err := in.Raise(t.Context(), caller, fill("😀")); !errors.Is(err, blocker.ErrInvalid) {
		t.Errorf("four-byte text at every limit: err = %v, want ErrInvalid", err)
	}
}

// sample is one fake secret from the masking corpus.
type sample struct{ kind, text, needle string }

// loadCorpus reads the masking package's corpus of fake secrets.
func loadCorpus(t *testing.T) []sample {
	t.Helper()
	f, err := os.Open("../mask/testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []sample
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(strings.ReplaceAll(line, `\n`, "\n"), "\t")
		if len(fields) != 3 {
			t.Fatalf("corpus line %q: want 3 fields", line)
		}
		out = append(out, sample{fields[0], fields[1], fields[2]})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("the corpus is empty")
	}
	return out
}

// field is one free-text field of a blocker: how to put text in the input
// and how to read it from the blocker.
type field struct {
	name string
	put  func(*blocker.Input, string)
	get  func(blocker.Blocker) string
}

var freeText = []field{
	{"question", func(in *blocker.Input, s string) { in.Question = s }, func(b blocker.Blocker) string { return b.Question }},
	{"option", func(in *blocker.Input, s string) { in.Options[1] = s }, func(b blocker.Blocker) string { return b.Options[1] }},
	{"holds_up", func(in *blocker.Input, s string) { in.HoldsUp = s }, func(b blocker.Blocker) string { return b.HoldsUp }},
	{"evidence text", func(in *blocker.Input, s string) { in.Evidence[0].Text = s },
		func(b blocker.Blocker) string { return b.Evidence[0].Text }},
	{"evidence source", func(in *blocker.Input, s string) { in.Evidence[0].Source = &s },
		func(b blocker.Blocker) string { return b.Evidence[0].Source }},
}

// Every corpus secret, in every free-text field, is masked in the blocker
// as raised and as read back, and is in none of the bytes stored.
func TestRaiseMasksTheCorpusInEveryFreeTextField(t *testing.T) {
	in, k := newIntake(t)
	for _, s := range loadCorpus(t) {
		for _, f := range freeText {
			t.Run(f.name+"/"+s.kind, func(t *testing.T) {
				inp := input()
				f.put(&inp, s.text)
				got, e := raise(t, in, inp)
				back, err := blocker.Open(t.Context(), k, alice, e)
				if err != nil {
					t.Fatal(err)
				}
				for when, b := range map[string]blocker.Blocker{"raised": got, "read back": back} {
					text := f.get(b)
					if strings.Contains(text, s.needle) {
						t.Errorf("%s: the secret survived in %q", when, text)
					}
					if !strings.Contains(text, "[masked:"+s.kind+"]") {
						t.Errorf("%s: no [masked:%s] marker in %q", when, s.kind, text)
					}
				}
				for name, b := range storedForms(t, e) {
					if bytes.Contains(b, []byte(s.needle)) {
						t.Errorf("the %s bytes hold the secret", name)
					}
				}
			})
		}
	}
}

// storedForms returns the event, placed in a chain, in every form it is
// stored or sent in: the canonical bytes and the protobuf envelope. Since the
// Data is JSON, which carries bytes as base64, it adds each base64 string
// value in the Data, decoded, so text hidden only by base64 is found too.
func storedForms(t *testing.T, e eventlog.Event) map[string][]byte {
	t.Helper()
	sealed := e.Seal(eventlog.Anchor{})
	pb, err := proto.Marshal(sealed.ToProto())
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string][]byte{"canonical": sealed.MarshalCanonical(), "protobuf": pb}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("the data is not JSON: %v", err)
	}
	for k, v := range data {
		if s, ok := v.(string); ok {
			if b, err := base64.StdEncoding.DecodeString(s); err == nil {
				forms["base64 data field "+k] = b
			}
		}
	}
	return forms
}

// The stored bytes hold none of the sensitive fields' text, while the clear
// fields kept for indexing are there.
func TestStoredBytesHoldNoPlainText(t *testing.T) {
	in, _ := newIntake(t)
	inp := input()
	inp.Question = "QUESTIONplaintext which way"
	inp.Options = []string{"OPTIONplaintextONE", "OPTIONplaintextTWO"}
	inp.HoldsUp = "HOLDSUPplaintext step"
	inp.Evidence[0].Text = "EVIDENCEplaintext seen"
	inp.Evidence[0].Source = ptr("SOURCEplaintext/file")
	b, e := raise(t, in, inp)
	for name, stored := range storedForms(t, e) {
		for _, plain := range []string{"plaintext", "QUESTIONplaintext", "OPTIONplaintext", "HOLDSUPplaintext",
			"EVIDENCEplaintext", "SOURCEplaintext", "which way", "/file"} {
			if bytes.Contains(stored, []byte(plain)) {
				t.Errorf("the %s bytes hold %q", name, plain)
			}
		}
		if strings.HasPrefix(name, "base64") {
			continue
		}
		for _, clear := range []string{b.ID, "builder-1", "sess_01", `"level":"C"`, "2026-12-18T09:58:00Z"} {
			if !bytes.Contains(stored, []byte(clear)) {
				t.Errorf("the %s bytes lack the clear field %q", name, clear)
			}
		}
	}
}

func TestDestroyedKeyMakesTheBlockerUnreadable(t *testing.T) {
	in, k := newIntake(t)
	ctx := t.Context()
	_, e := raise(t, in, input())
	if err := k.DestroyKey(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Open(ctx, k, alice, e); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("open after destroy: err = %v, want ErrKeyDestroyed", err)
	}
	if _, _, err := in.Raise(ctx, caller, input()); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("raise after destroy: err = %v, want ErrKeyDestroyed", err)
	}
}

func TestOpenRefusesAnotherCustomersReader(t *testing.T) {
	in, k := newIntake(t)
	_, e := raise(t, in, input())
	if _, err := blocker.Open(t.Context(), k, bob, e); !errors.Is(err, blocker.ErrForbidden) {
		t.Errorf("err = %v, want ErrForbidden", err)
	}
}

// Sealed content moved to another customer or another blocker does not open.
func TestOpenRefusesMovedContent(t *testing.T) {
	in, k := newIntake(t)
	ctx := t.Context()
	_, e := raise(t, in, input())
	other, _ := raise(t, in, input())
	if _, err := k.Encrypt(ctx, bob, "r", []byte("make bob's key"), nil); err != nil {
		t.Fatal(err)
	}

	moved := e
	moved.Customer = bob
	if _, err := blocker.Open(ctx, k, bob, moved); !errors.Is(err, sealing.ErrDecrypt) {
		t.Errorf("moved to another customer: err = %v, want ErrDecrypt", err)
	}
	renamed := e
	renamed.Data = bytes.Replace(e.Data, []byte(e.Subject), []byte(other.ID), 1)
	renamed.Subject = other.ID
	if _, err := blocker.Open(ctx, k, alice, renamed); !errors.Is(err, sealing.ErrDecrypt) {
		t.Errorf("moved to another blocker: err = %v, want ErrDecrypt", err)
	}
}

func TestOpenRefusesOtherEvents(t *testing.T) {
	in, k := newIntake(t)
	_, e := raise(t, in, input())
	cases := map[string]func(*eventlog.Event){
		"another type":    func(e *eventlog.Event) { e.Type = "dev.dispatchyard.other" },
		"another version": func(e *eventlog.Event) { e.SchemaVersion = 2 },
		"broken data":     func(e *eventlog.Event) { e.Data = []byte("{") },
		"another subject": func(e *eventlog.Event) { e.Subject = "blk_other" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			bad := e
			edit(&bad)
			if _, err := blocker.Open(t.Context(), k, alice, bad); !errors.Is(err, blocker.ErrMalformed) {
				t.Errorf("err = %v, want ErrMalformed", err)
			}
		})
	}
}

// Raise reads the time from its clock, never from the system.
func TestRaiseUsesItsClock(t *testing.T) {
	k := newKeyring(t)
	later := now.Add(48 * time.Hour)
	in := blocker.NewIntake(k, func() time.Time { return later })
	b, e, err := in.Raise(context.Background(), caller, input())
	if !errors.Is(err, blocker.ErrInvalid) {
		t.Fatalf("a deadline before the clock: err = %v, want ErrInvalid", err)
	}
	inp := input()
	inp.Deadline = nil
	if b, e, err = in.Raise(t.Context(), caller, inp); err != nil {
		t.Fatal(err)
	}
	if !b.RaisedAt.Equal(later) || !e.Time.Equal(later) {
		t.Errorf("raised at %v, event time %v; want %v", b.RaisedAt, e.Time, later)
	}
}
