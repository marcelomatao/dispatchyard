package plugins

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// logged is what logLinesAt wrote, one JSON record a line.
func logged(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// A plugin's stderr reaches the log a line at a time, each cut at
// maxLogLine, and at most logLinesPerMinute a minute: the rest are
// dropped and counted, and the count is logged.
func TestPluginStderrIsBounded(t *testing.T) {
	var in strings.Builder
	in.WriteString("first\n")
	in.WriteString(strings.Repeat("x", maxLogLine+10) + "\n")
	for range logLinesPerMinute + 5 {
		in.WriteString("again\n")
	}
	in.WriteString("no newline at the end")
	var out bytes.Buffer
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	logLinesAt(slog.New(slog.NewJSONHandler(&out, nil)), strings.NewReader(in.String()), func() time.Time { return at })
	got := logged(t, &out)
	if len(got) != logLinesPerMinute+1 {
		t.Fatalf("%d records, want %d lines and a count", len(got), logLinesPerMinute+1)
	}
	if got[0]["line"] != "first" {
		t.Errorf("first record %v", got[0])
	}
	if l, _ := got[1]["line"].(string); len(l) != maxLogLine || got[1]["cut_at_bytes"] == nil {
		t.Errorf("a long line was logged as %d bytes, %v; want cut at %d", len(l), got[1]["cut_at_bytes"], maxLogLine)
	}
	if last := got[len(got)-1]; last["dropped_lines"] != float64(8) {
		t.Errorf("last record %v, want 8 dropped lines counted", last)
	}
}

// A new minute logs again, after saying how many the last one dropped.
func TestPluginStderrBoundIsPerMinute(t *testing.T) {
	var in strings.Builder
	for range logLinesPerMinute + 3 {
		in.WriteString("busy\n")
	}
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	n := 0
	now := func() time.Time {
		n++
		if n > logLinesPerMinute+2 { // the window, then 601 lines in the first minute
			return at.Add(time.Minute)
		}
		return at
	}
	var out bytes.Buffer
	logLinesAt(slog.New(slog.NewJSONHandler(&out, nil)), strings.NewReader(in.String()), now)
	got := logged(t, &out)
	lines, counts := 0, 0
	for _, r := range got {
		if r["line"] != nil {
			lines++
		}
		if r["dropped_lines"] != nil {
			counts++
		}
	}
	if lines != logLinesPerMinute+2 || counts != 1 {
		t.Errorf("%d lines and %d counts logged, want %d lines and 1 count", lines, counts, logLinesPerMinute+2)
	}
}
