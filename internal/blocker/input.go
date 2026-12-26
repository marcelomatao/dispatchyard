package blocker

import (
	"fmt"
	"time"
	"unicode/utf8"
)

// Limits of the raise_blocker input, the same as in version 3 of its
// published schema, api/dispatchyard/mcp/v3/raise_blocker.input.json; a test
// keeps them equal. Lengths count characters (Unicode code points), as JSON
// Schema does, not bytes.
const (
	MaxSessionIDLen    = 128
	MaxQuestionLen     = 2000
	MinOptions         = 2
	MaxOptions         = 10
	MaxOptionLen       = 200
	MaxHoldsUpLen      = 1000
	MaxEvidence        = 20
	MaxSeenAtLen       = 64
	MaxEvidenceTextLen = 4000
	MaxSourceLen       = 500
	MaxDeadlineLen     = 64
	MaxKindLen         = 64
	MaxRepoLen         = 256
)

// Bounds on the times in a blocker, which the schema leaves to the broker.
const (
	// MaxClockSkew is how far after the broker's clock an evidence time may
	// be, since the agent's clock may run a little ahead.
	MaxClockSkew = time.Minute
	// MaxDeadline is how far ahead a deadline may be.
	MaxDeadline = 30 * 24 * time.Hour
)

// Input is the raise_blocker tool's arguments, as version 3 of its schema
// defines them. A nil Options, Evidence, Source, Deadline, Kind or Repo means the field
// was left out; an empty one was given empty.
type Input struct {
	SessionID string          `json:"session_id"`
	Question  string          `json:"question"`
	Options   []string        `json:"options,omitempty"`
	HoldsUp   string          `json:"holds_up"`
	Evidence  []EvidenceInput `json:"evidence,omitempty"`
	Level     string          `json:"level"`
	Deadline  *string         `json:"deadline,omitempty"`
	// Kind and Repo say what a rule must cover to answer the blocker.
	Kind *string `json:"kind,omitempty"`
	Repo *string `json:"repo,omitempty"`
}

// EvidenceInput is one piece of evidence in an Input.
type EvidenceInput struct {
	SeenAt string  `json:"seen_at"`
	Text   string  `json:"text"`
	Source *string `json:"source,omitempty"`
}

// checked is what check reads from an Input besides its text.
type checked struct {
	level    Level
	deadline time.Time   // zero when none was given
	seenAt   []time.Time // one per evidence item
}

// check checks every field of in against the schema's rules and the
// broker's bounds on time, with now as the broker's clock.
func check(in Input, now time.Time) (checked, error) {
	var c checked
	if !validSessionID(in.SessionID) {
		return c, invalidf("session_id is empty, over %d characters or not letters, digits, _ and -",
			MaxSessionIDLen)
	}
	if err := checkText("question", in.Question, MaxQuestionLen); err != nil {
		return c, err
	}
	if err := checkText("holds_up", in.HoldsUp, MaxHoldsUpLen); err != nil {
		return c, err
	}
	if err := checkOptions(in.Options); err != nil {
		return c, err
	}
	if in.Kind != nil && !ValidKind(*in.Kind) {
		return c, invalidf("kind is empty, over %d characters or not lower-case letters, digits and -", MaxKindLen)
	}
	if in.Repo != nil {
		if err := checkText("repo", *in.Repo, MaxRepoLen); err != nil {
			return c, err
		}
	}
	var err error
	if c.level, err = ParseLevel(in.Level); err != nil {
		return c, err
	}
	if c.seenAt, err = checkEvidence(in.Evidence, now); err != nil {
		return c, err
	}
	if in.Deadline != nil {
		if c.deadline, err = parseTime("deadline", *in.Deadline, MaxDeadlineLen); err != nil {
			return c, err
		}
		if !c.deadline.After(now) || c.deadline.Sub(now) > MaxDeadline {
			return c, invalidf("deadline is not in the next %v", MaxDeadline)
		}
	}
	return c, nil
}

func checkOptions(options []string) error {
	if options == nil {
		return nil
	}
	if len(options) < MinOptions || len(options) > MaxOptions {
		return invalidf("options has %d items, want %d to %d", len(options), MinOptions, MaxOptions)
	}
	seen := make(map[string]int, len(options))
	for i, o := range options {
		if err := checkText(fmt.Sprintf("options[%d]", i), o, MaxOptionLen); err != nil {
			return err
		}
		if j, ok := seen[o]; ok {
			return invalidf("options[%d] repeats options[%d]", i, j)
		}
		seen[o] = i
	}
	return nil
}

func checkEvidence(evidence []EvidenceInput, now time.Time) ([]time.Time, error) {
	if len(evidence) > MaxEvidence {
		return nil, invalidf("evidence has %d items, over %d", len(evidence), MaxEvidence)
	}
	var times []time.Time
	for i, ev := range evidence {
		field := fmt.Sprintf("evidence[%d]", i)
		seen, err := parseTime(field+".seen_at", ev.SeenAt, MaxSeenAtLen)
		if err != nil {
			return nil, err
		}
		if seen.Sub(now) > MaxClockSkew {
			return nil, invalidf("%s.seen_at is in the future", field)
		}
		if err := checkText(field+".text", ev.Text, MaxEvidenceTextLen); err != nil {
			return nil, err
		}
		if ev.Source != nil {
			if err := checkText(field+".source", *ev.Source, MaxSourceLen); err != nil {
				return nil, err
			}
		}
		times = append(times, seen)
	}
	return times, nil
}

// checkText checks that s is UTF-8 of 1 to most characters.
func checkText(field, s string, most int) error {
	if !utf8.ValidString(s) {
		return invalidf("%s is not valid UTF-8", field)
	}
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return invalidf("%s is empty", field)
	case n > most:
		return invalidf("%s is %d characters, over %d", field, n, most)
	}
	return nil
}

// parseTime parses an RFC 3339 date-time of at most most characters.
func parseTime(field, s string, most int) (time.Time, error) {
	if len(s) > most {
		return time.Time{}, invalidf("%s is over %d characters", field, most)
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, invalidf("%s is not an RFC 3339 date-time", field)
	}
	// The blocker keeps its times in UTC, as RFC 3339, which has four
	// digits for the year: an offset can carry a time past them.
	t = t.UTC()
	if y := t.Year(); y < 0 || y > 9999 {
		return time.Time{}, invalidf("%s is outside the years 0000 to 9999 in UTC", field)
	}
	return t, nil
}

// validSessionID reports whether id matches the schema's ^[A-Za-z0-9_-]+$
// and its length limit.
func validSessionID(id string) bool {
	if id == "" || len(id) > MaxSessionIDLen {
		return false
	}
	for _, r := range []byte(id) {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// ValidKind reports whether kind matches the schema's ^[a-z0-9-]+$ and its
// length limit.
func ValidKind(kind string) bool {
	if kind == "" || len(kind) > MaxKindLen {
		return false
	}
	for _, r := range []byte(kind) {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}
