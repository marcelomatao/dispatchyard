package blocker

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func ptr(s string) *string { return &s }

// validInput returns an input that passes every check, with each optional
// field present.
func validInput() Input {
	return Input{
		SessionID: "sess_01",
		Question:  "Which database should the migration target?",
		Options:   []string{"postgres", "sqlite"},
		HoldsUp:   "the schema migration step",
		Evidence: []EvidenceInput{
			{SeenAt: testNow.Add(-time.Minute).Format(time.RFC3339), Text: "two configs disagree", Source: ptr("config.yaml")},
		},
		Level:    "C",
		Deadline: ptr(testNow.Add(time.Hour).Format(time.RFC3339)),
	}
}

func TestCheckAcceptsAValidInput(t *testing.T) {
	got, err := check(validInput(), testNow)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if got.level != LevelC {
		t.Errorf("level = %v, want C", got.level)
	}
	if !got.deadline.Equal(testNow.Add(time.Hour)) {
		t.Errorf("deadline = %v, want %v", got.deadline, testNow.Add(time.Hour))
	}
	if len(got.seenAt) != 1 || !got.seenAt[0].Equal(testNow.Add(-time.Minute)) {
		t.Errorf("seen at = %v", got.seenAt)
	}
}

func TestCheckAcceptsOnlyTheRequiredFields(t *testing.T) {
	in := Input{SessionID: "s", Question: "q?", HoldsUp: "h", Level: "D"}
	got, err := check(in, testNow)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !got.deadline.IsZero() || got.seenAt != nil {
		t.Errorf("got deadline %v and seen at %v for an input with neither", got.deadline, got.seenAt)
	}
}

// A two-byte character, so a limit counted in bytes instead of characters
// fails the "at the limit" cases.
const wide = "é"

func evidenceN(n int) []EvidenceInput {
	out := make([]EvidenceInput, n)
	for i := range out {
		out[i] = EvidenceInput{SeenAt: testNow.Format(time.RFC3339), Text: "seen"}
	}
	return out
}

func optionsN(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "option " + strings.Repeat("x", i+1)
	}
	return out
}

// Each limit: at the limit passes, one over fails.
func TestCheckLimits(t *testing.T) {
	type edit func(*Input)
	cases := []struct {
		name     string
		at, over edit
	}{
		{"session id length",
			func(in *Input) { in.SessionID = strings.Repeat("a", MaxSessionIDLen) },
			func(in *Input) { in.SessionID = strings.Repeat("a", MaxSessionIDLen+1) }},
		{"question length",
			func(in *Input) { in.Question = strings.Repeat(wide, MaxQuestionLen) },
			func(in *Input) { in.Question = strings.Repeat(wide, MaxQuestionLen+1) }},
		{"holds up length",
			func(in *Input) { in.HoldsUp = strings.Repeat(wide, MaxHoldsUpLen) },
			func(in *Input) { in.HoldsUp = strings.Repeat(wide, MaxHoldsUpLen+1) }},
		{"option count, most",
			func(in *Input) { in.Options = optionsN(MaxOptions) },
			func(in *Input) { in.Options = optionsN(MaxOptions + 1) }},
		{"option count, fewest",
			func(in *Input) { in.Options = optionsN(MinOptions) },
			func(in *Input) { in.Options = optionsN(MinOptions - 1) }},
		{"option length",
			func(in *Input) { in.Options[0] = strings.Repeat(wide, MaxOptionLen) },
			func(in *Input) { in.Options[0] = strings.Repeat(wide, MaxOptionLen+1) }},
		{"evidence count",
			func(in *Input) { in.Evidence = evidenceN(MaxEvidence) },
			func(in *Input) { in.Evidence = evidenceN(MaxEvidence + 1) }},
		{"evidence text length",
			func(in *Input) { in.Evidence[0].Text = strings.Repeat(wide, MaxEvidenceTextLen) },
			func(in *Input) { in.Evidence[0].Text = strings.Repeat(wide, MaxEvidenceTextLen+1) }},
		{"evidence source length",
			func(in *Input) { in.Evidence[0].Source = ptr(strings.Repeat(wide, MaxSourceLen)) },
			func(in *Input) { in.Evidence[0].Source = ptr(strings.Repeat(wide, MaxSourceLen+1)) }},
		{"evidence seen at length",
			func(in *Input) { in.Evidence[0].SeenAt = padTime(testNow, MaxSeenAtLen) },
			func(in *Input) { in.Evidence[0].SeenAt = padTime(testNow, MaxSeenAtLen+1) }},
		{"deadline length",
			func(in *Input) { in.Deadline = ptr(padTime(testNow.Add(time.Hour), MaxDeadlineLen)) },
			func(in *Input) { in.Deadline = ptr(padTime(testNow.Add(time.Hour), MaxDeadlineLen+1)) }},
		{"evidence seen in the future",
			func(in *Input) { in.Evidence[0].SeenAt = testNow.Add(MaxClockSkew).Format(time.RFC3339Nano) },
			func(in *Input) {
				in.Evidence[0].SeenAt = testNow.Add(MaxClockSkew + time.Nanosecond).Format(time.RFC3339Nano)
			}},
		{"deadline in the future",
			func(in *Input) { in.Deadline = ptr(testNow.Add(time.Nanosecond).Format(time.RFC3339Nano)) },
			func(in *Input) { in.Deadline = ptr(testNow.Format(time.RFC3339Nano)) }},
		{"deadline not too far",
			func(in *Input) { in.Deadline = ptr(testNow.Add(MaxDeadline).Format(time.RFC3339Nano)) },
			func(in *Input) {
				in.Deadline = ptr(testNow.Add(MaxDeadline + time.Nanosecond).Format(time.RFC3339Nano))
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := validInput()
			tc.at(&at)
			if _, err := check(at, testNow); err != nil {
				t.Errorf("at the limit: %v", err)
			}
			over := validInput()
			tc.over(&over)
			if _, err := check(over, testNow); !errors.Is(err, ErrInvalid) {
				t.Errorf("over the limit: err = %v, want ErrInvalid", err)
			}
		})
	}
}

// padTime formats tm as RFC 3339 with enough fractional-second digits to make
// it n characters long.
func padTime(tm time.Time, n int) string {
	s := tm.UTC().Format("2006-01-02T15:04:05")
	return s + "." + strings.Repeat("0", n-len(s)-2) + "Z"
}

func TestCheckRefuses(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Input)
	}{
		{"empty session id", func(in *Input) { in.SessionID = "" }},
		{"session id outside the pattern", func(in *Input) { in.SessionID = "a b" }},
		{"session id with a slash", func(in *Input) { in.SessionID = "a/b" }},
		{"empty question", func(in *Input) { in.Question = "" }},
		{"empty holds up", func(in *Input) { in.HoldsUp = "" }},
		{"empty option", func(in *Input) { in.Options[1] = "" }},
		{"empty option list", func(in *Input) { in.Options = []string{} }},
		{"repeated option", func(in *Input) { in.Options = []string{"yes", "yes"} }},
		{"empty evidence text", func(in *Input) { in.Evidence[0].Text = "" }},
		{"empty evidence source", func(in *Input) { in.Evidence[0].Source = ptr("") }},
		{"missing seen at", func(in *Input) { in.Evidence[0].SeenAt = "" }},
		{"seen at not a date-time", func(in *Input) { in.Evidence[0].SeenAt = "yesterday" }},
		{"seen at with no zone", func(in *Input) { in.Evidence[0].SeenAt = "2026-12-18T09:00:00" }},
		{"seen at before year 0 in UTC", func(in *Input) { in.Evidence[0].SeenAt = "0000-01-01T00:00:00+00:01" }},
		{"empty deadline", func(in *Input) { in.Deadline = ptr("") }},
		{"deadline not a date-time", func(in *Input) { in.Deadline = ptr("tomorrow") }},
		{"empty level", func(in *Input) { in.Level = "" }},
		{"lower-case level", func(in *Input) { in.Level = "c" }},
		{"level E", func(in *Input) { in.Level = "E" }},
		{"question not UTF-8", func(in *Input) { in.Question = "bad \xff byte" }},
		{"option not UTF-8", func(in *Input) { in.Options[0] = "\xc3" }},
		{"evidence text not UTF-8", func(in *Input) { in.Evidence[0].Text = "\xff" }},
		{"source not UTF-8", func(in *Input) { in.Evidence[0].Source = ptr("\xff") }},
		{"holds up not UTF-8", func(in *Input) { in.HoldsUp = "\xff" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.edit(&in)
			if _, err := check(in, testNow); !errors.Is(err, ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

// An error names the field and the rule, never the text, so it is safe to
// log and to return to the agent.
func TestCheckErrorsHoldNoInputText(t *testing.T) {
	const secret = "ghp_FAKEexample000000000000000000000000X"
	in := validInput()
	in.Question = secret + strings.Repeat("x", MaxQuestionLen)
	_, err := check(in, testNow)
	if err == nil {
		t.Fatal("check passed an over-long question")
	}
	if strings.Contains(err.Error(), "FAKEexample") {
		t.Errorf("error holds the input text: %v", err)
	}
	if !strings.Contains(err.Error(), "question") {
		t.Errorf("error does not name the field: %v", err)
	}
}
