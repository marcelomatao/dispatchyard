package blocker

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var checkNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func seenAgo(ds ...time.Duration) []Evidence {
	var out []Evidence
	for _, d := range ds {
		out = append(out, Evidence{SeenAt: checkNow.Add(-d), Text: "seen"})
	}
	return out
}

func TestChecksDefaults(t *testing.T) {
	c := Checks{}.withDefaults()
	if c.MaxEvidenceAge != DefaultMaxEvidenceAge || c.DuplicateWindow != DefaultDuplicateWindow {
		t.Errorf("zero Checks = %+v, want the defaults", c)
	}
	set := Checks{MaxEvidenceAge: time.Minute, DuplicateWindow: time.Hour}
	if got := set.withDefaults(); got != set {
		t.Errorf("set Checks = %+v, want %+v", got, set)
	}
}

func TestChecksFresh(t *testing.T) {
	c := Checks{MaxEvidenceAge: 15 * time.Minute}
	cases := []struct {
		name     string
		evidence []Evidence
		stale    int // index named in the error; -1 for fresh
	}{
		{"no evidence", nil, -1},
		{"seen just now", seenAgo(0), -1},
		{"seen a little in the future, within the clock skew", seenAgo(-30 * time.Second), -1},
		{"seen exactly the bound ago", seenAgo(15 * time.Minute), -1},
		{"seen a nanosecond past the bound", seenAgo(15*time.Minute + time.Nanosecond), 0},
		{"seen a day ago", seenAgo(24 * time.Hour), 0},
		{"one stale piece among fresh ones", seenAgo(time.Minute, 2*time.Minute, time.Hour, 0), 2},
		{"the first stale piece is named", seenAgo(time.Minute, time.Hour, 2*time.Hour), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := c.fresh(Blocker{Evidence: tc.evidence}, checkNow)
			if tc.stale < 0 {
				if err != nil {
					t.Fatalf("err = %v, want fresh", err)
				}
				return
			}
			if !errors.Is(err, ErrStaleEvidence) {
				t.Fatalf("err = %v, want ErrStaleEvidence", err)
			}
			msg := err.Error()
			for _, want := range []string{"evidence[" + string(rune('0'+tc.stale)) + "]", "recheck your last step", "raise"} {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q does not say %q", msg, want)
				}
			}
		})
	}
}

func earlierBlocker() Blocker {
	return Blocker{
		ID: "blk_1", Customer: "alice", Agent: "builder-1", SessionID: "sess_1", Level: LevelC,
		RaisedAt: checkNow.Add(-10 * time.Minute), Deadline: checkNow.Add(time.Hour),
		Question: "Which database?", Options: []string{"postgres", "sqlite"}, HoldsUp: "the migration",
		Evidence: seenAgo(11 * time.Minute),
	}
}

func TestChecksDuplicate(t *testing.T) {
	c := Checks{DuplicateWindow: time.Hour}
	cases := []struct {
		name   string
		change func(b, earlier *Blocker)
		dup    bool
	}{
		{"the same blocker raised again", func(_, _ *Blocker) {}, true},
		{"from another session of the same agent", func(b, _ *Blocker) { b.SessionID = "sess_2" }, true},
		{"with other evidence, level, holds_up and deadline",
			func(b, _ *Blocker) {
				b.Evidence, b.Level, b.HoldsUp, b.Deadline = seenAgo(0), LevelD, "the deploy", time.Time{}
			}, true},
		{"with the options in another order", func(b, _ *Blocker) { b.Options = []string{"sqlite", "postgres"} }, true},
		{"from another agent", func(b, _ *Blocker) { b.Agent = "builder-2" }, false},
		{"for another customer", func(b, _ *Blocker) { b.Customer = "bob" }, false},
		{"about another repository", func(b, _ *Blocker) { b.Repo = "acme/other" }, false},
		{"of another kind", func(b, _ *Blocker) { b.Kind = "other" }, false},
		{"another question", func(b, _ *Blocker) { b.Question = "Which database now?" }, false},
		{"the question with other case", func(b, _ *Blocker) { b.Question = "which database?" }, false},
		{"one option changed", func(b, _ *Blocker) { b.Options = []string{"postgres", "mysql"} }, false},
		{"an option added", func(b, _ *Blocker) { b.Options = []string{"postgres", "sqlite", "mysql"} }, false},
		{"no options against options", func(b, _ *Blocker) { b.Options = nil }, false},
		{"both without options", func(b, e *Blocker) { b.Options, e.Options = nil, nil }, true},
		{"the earlier one with no deadline", func(_, e *Blocker) { e.Deadline = time.Time{} }, true},
		{"the earlier one's deadline passed", func(_, e *Blocker) { e.Deadline = checkNow.Add(-time.Second) }, false},
		{"the earlier one's deadline is now", func(_, e *Blocker) { e.Deadline = checkNow }, false},
		{"the earlier one raised just inside the window",
			func(_, e *Blocker) { e.RaisedAt, e.Deadline = checkNow.Add(-time.Hour+time.Nanosecond), time.Time{} }, true},
		{"the earlier one raised exactly the window ago",
			func(_, e *Blocker) { e.RaisedAt, e.Deadline = checkNow.Add(-time.Hour), time.Time{} }, false},
		{"the earlier one raised after now, by another broker's clock",
			func(_, e *Blocker) { e.RaisedAt = checkNow.Add(time.Second) }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			earlier := earlierBlocker()
			b := earlierBlocker()
			b.ID, b.RaisedAt, b.Evidence = "blk_2", checkNow, seenAgo(time.Second)
			tc.change(&b, &earlier)
			if got := c.duplicate(b, earlier, checkNow); got != tc.dup {
				t.Errorf("duplicate = %v, want %v", got, tc.dup)
			}
		})
	}
}

// The options are compared as a set without the caller's slices changing.
func TestChecksDuplicateLeavesTheOptionsAsTheyWere(t *testing.T) {
	earlier := earlierBlocker()
	b := earlierBlocker()
	b.Options = []string{"sqlite", "postgres"}
	if !(Checks{}).withDefaults().duplicate(b, earlier, checkNow) {
		t.Fatal("not a duplicate")
	}
	if b.Options[0] != "sqlite" || earlier.Options[0] != "postgres" {
		t.Errorf("options reordered: %v, %v", b.Options, earlier.Options)
	}
}
