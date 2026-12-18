package blocker

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/mask"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// fuzzNow is the broker's clock in FuzzRaise.
var fuzzNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// fuzzRaise is one FuzzRaise input: a raise_blocker call's fields, with
// counts and flags that say which of the optional fields it gives.
type fuzzRaise struct {
	session, question, holdsUp, level string
	option                            string
	options                           uint8 // 0: no options; n: n options, from option
	seenAt, text, source              string
	evidence                          uint8 // how many copies of the one piece of evidence
	hasSource, hasDeadline            bool
	deadline                          string
}

// input returns f as the Input a transport hands Raise.
func (f fuzzRaise) input() Input {
	in := Input{SessionID: f.session, Question: f.question, HoldsUp: f.holdsUp, Level: f.level}
	if f.options > 0 {
		// Up to two more than the schema allows, each made distinct by its
		// index, except that the first two are the same when option ends
		// in "=": a repeat to refuse.
		for i := range int(f.options % (MaxOptions + 3)) {
			o := f.option
			if i > 0 && !strings.HasSuffix(f.option, "=") {
				o += strings.Repeat("!", i)
			}
			in.Options = append(in.Options, o)
		}
		if in.Options == nil {
			in.Options = []string{}
		}
	}
	for range int(f.evidence % (MaxEvidence + 2)) {
		ev := EvidenceInput{SeenAt: f.seenAt, Text: f.text}
		if f.hasSource {
			ev.Source = &f.source
		}
		in.Evidence = append(in.Evidence, ev)
	}
	if f.hasDeadline {
		in.Deadline = &f.deadline
	}
	return in
}

func (f fuzzRaise) add(fz *testing.F) {
	fz.Add(f.session, f.question, f.holdsUp, f.level, f.option, f.options, f.seenAt, f.text, f.source,
		f.evidence, f.hasSource, f.hasDeadline, f.deadline)
}

// Whatever an agent sends, Raise refuses it as invalid or returns a blocker
// whose free text is masked and whose event keeps that text sealed, and
// the event opens to the same blocker.
func FuzzRaise(f *testing.F) {
	good := fuzzRaise{
		session: "sess_01", question: "Deploy to staging?", holdsUp: "the staging deploy", level: "C",
		option: "yes", options: 2, seenAt: "2026-12-18T09:59:00Z", text: "all tests pass",
		source: "go test ./...", evidence: 1, hasSource: true, hasDeadline: true, deadline: "2026-12-19T10:00:00Z",
	}
	good.add(f)
	for _, change := range []func(*fuzzRaise){
		func(r *fuzzRaise) { r.question = "use password=FAKEfuzzPassw0rd now" },
		func(r *fuzzRaise) { r.option = "token ghp_FAKEexample000000000000000000000000X=" },
		func(r *fuzzRaise) { r.options = 1 },
		func(r *fuzzRaise) { r.options = MaxOptions + 2 },
		func(r *fuzzRaise) { r.evidence = MaxEvidence + 1 },
		func(r *fuzzRaise) { r.question = strings.Repeat("é", MaxQuestionLen) },
		func(r *fuzzRaise) { r.question = strings.Repeat("x", MaxQuestionLen+1) },
		func(r *fuzzRaise) { r.holdsUp = strings.Repeat("\x00\x1b[2J\u202e", 300) },
		func(r *fuzzRaise) { r.question = "bad \xff\xfe utf-8" },
		func(r *fuzzRaise) { r.text = "" },
		func(r *fuzzRaise) { r.session = "../../etc" },
		func(r *fuzzRaise) { r.session = strings.Repeat("a", MaxSessionIDLen+1) },
		func(r *fuzzRaise) { r.level = "c" },
		func(r *fuzzRaise) { r.level = "E" },
		func(r *fuzzRaise) { r.seenAt = "2026-12-18T10:01:00.000000001Z" },
		func(r *fuzzRaise) { r.deadline = "2027-01-17T10:00:00.000000001Z" },
		func(r *fuzzRaise) { r.deadline = "2026-12-18T10:00:00Z" },
		func(r *fuzzRaise) { r.deadline = "NaN" },
		func(r *fuzzRaise) { r.hasSource, r.source = true, "" },
	} {
		r := good
		change(&r)
		r.add(f)
	}
	m, err := sealing.GenerateMasterKey(filepath.Join(f.TempDir(), "master.key"))
	if err != nil {
		f.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	intake := NewIntake(keys, func() time.Time { return fuzzNow })
	caller := Caller{Agent: "fuzz-bot", Customer: "acme"}
	f.Fuzz(func(t *testing.T, session, question, holdsUp, level, option string, options uint8,
		seenAt, text, source string, evidence uint8, hasSource, hasDeadline bool, deadline string,
	) {
		in := fuzzRaise{session, question, holdsUp, level, option, options, seenAt, text, source,
			evidence, hasSource, hasDeadline, deadline}.input()
		b, e, err := intake.Raise(t.Context(), caller, in)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Raise refused the input with %v, which is not ErrInvalid", err)
			}
			for _, s := range freeText(in) {
				if len(s) >= 32 && strings.Contains(err.Error(), s) {
					t.Fatalf("the refusal %q echoes the input's text", err)
				}
			}
			return
		}
		checkRaised(t, in, b, e)
		opened, err := Open(t.Context(), keys, caller.Customer, e)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if !reflect.DeepEqual(opened, b) {
			t.Fatalf("the event opens to\n%+v\nnot the blocker raised\n%+v", opened, b)
		}
	})
}

// freeText returns the free text fields of in, which only their sealed
// event may hold.
func freeText(in Input) []string {
	out := append([]string{in.Question, in.HoldsUp}, in.Options...)
	for _, ev := range in.Evidence {
		out = append(out, ev.Text)
		if ev.Source != nil {
			out = append(out, *ev.Source)
		}
	}
	return out
}

// checkRaised checks that b is in with its free text masked, and that e
// holds only the clear fields in clear.
func checkRaised(t *testing.T, in Input, b Blocker, e eventlog.Event) {
	t.Helper()
	if err := e.Validate(); err != nil {
		t.Fatalf("the event is not valid: %v", err)
	}
	want := []string{mask.Mask(in.Question), mask.Mask(in.HoldsUp)}
	got := []string{b.Question, b.HoldsUp}
	for i, o := range in.Options {
		want, got = append(want, mask.Mask(o)), append(got, b.Options[i])
	}
	for i, ev := range in.Evidence {
		want, got = append(want, mask.Mask(ev.Text)), append(got, b.Evidence[i].Text)
		if ev.Source != nil {
			want, got = append(want, mask.Mask(*ev.Source)), append(got, b.Evidence[i].Source)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the blocker's text is %q, want it masked: %q", got, want)
	}
	dec := json.NewDecoder(bytes.NewReader(e.Data))
	dec.DisallowUnknownFields()
	var cf clearFields
	if err := dec.Decode(&cf); err != nil {
		t.Fatalf("the event's data is not the clear fields alone: %v\n%s", err, e.Data)
	}
	clearText := cf.BlockerID + cf.SessionID + cf.Agent
	for _, s := range got {
		if len(s) >= 16 && bytes.Contains(e.Data, []byte(s)) && !strings.Contains(clearText, s) {
			t.Fatalf("the event's clear data holds the sealed text %q", s)
		}
	}
}
