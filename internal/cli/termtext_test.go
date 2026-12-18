package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// Agent text reaches the terminal only after every control character and
// escape sequence is gone, so an agent cannot move the cursor, rewrite
// what the operator sees, set the window title or hide text.
func TestCleanLine(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{name: "plain", in: "Tag release 1.2 now?", want: "Tag release 1.2 now?"},
		{name: "unicode kept", in: "Déployer à 10 h ✓", want: "Déployer à 10 h ✓"},
		{name: "csi colour", in: "\x1b[31mred\x1b[0m text", want: "red text"},
		{name: "csi cursor move", in: "ok\x1b[2K\x1b[1Aforged", want: "okforged"},
		{name: "osc title bel", in: "a\x1b]0;pwned\x07b", want: "ab"},
		{name: "osc hyperlink st", in: "\x1b]8;;https://evil.test\x1b\\click\x1b]8;;\x1b\\", want: "click"},
		{name: "dcs", in: "a\x1bP1$qm\x1b\\b", want: "ab"},
		{name: "two byte escape", in: "a\x1bcb", want: "ab"},
		{name: "lone escape at end", in: "a\x1b", want: "a"},
		{name: "unterminated osc", in: "a\x1b]0;title", want: "a"},
		{name: "c1 csi", in: "a\u009b31mb", want: "a31mb"},
		{name: "c1 osc", in: "a\u009d0;t\u009cb", want: "a0;tb"},
		{name: "c0 controls", in: "a\x00b\x07c\x08d\x7fe\rf", want: "abcdef"},
		{name: "newline and tab become spaces", in: "one\ntwo\tthree", want: "one two three"},
		{name: "bidi overrides", in: "abc\u202edcba\u2066x\u2069", want: "abcdcbax"},
		{name: "invalid utf-8", in: "a\xffb", want: "a\ufffdb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cleanLine(tt.in); got != tt.want {
				t.Errorf("cleanLine(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// A block keeps its line breaks, and only them.
func TestCleanBlock(t *testing.T) {
	in := "first line\r\n\x1b[1Asecond\tline\n\u009b2Jthird"
	want := "first line\nsecond line\n2Jthird"
	if got := cleanBlock(in); got != want {
		t.Errorf("cleanBlock(%q) = %q, want %q", in, got, want)
	}
}

func TestTableAlignsAndCleans(t *testing.T) {
	var b bytes.Buffer
	tab := newTable(&b, "ID", "QUESTION")
	tab.row("b-1", "short")
	tab.row("b-22", "\x1b[31mlonger\x1b[0m\nquestion")
	if err := tab.flush(); err != nil {
		t.Fatal(err)
	}
	want := "ID    QUESTION\n" +
		"b-1   short\n" +
		"b-22  longer question\n"
	if b.String() != want {
		t.Errorf("table =\n%q\nwant\n%q", b.String(), want)
	}
}

// JSON output is the API's own JSON, one object, with C1 controls and bidi
// overrides escaped as well as the C0 controls JSON escapes anyway, so
// printing it raw to a terminal is safe too.
func TestWriteJSON(t *testing.T) {
	var b bytes.Buffer
	msg := &adminv1.Blocker{Id: "b-1", Question: "ok\x1b[2J\u009b2J\u202eevil", Options: []string{"yes"}}
	if err := writeJSON(&b, msg); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, raw := range []string{"\x1b", "\u009b", "\u202e"} {
		if strings.Contains(out, raw) {
			t.Errorf("the JSON holds %q raw:\n%s", raw, out)
		}
	}
	if !strings.HasSuffix(out, "}\n") {
		t.Errorf("the JSON does not end in one newline: %q", out)
	}
	var got struct {
		ID       string   `json:"id"`
		Question string   `json:"question"`
		Options  []string `json:"options"`
	}
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatalf("the output is not JSON: %v\n%s", err, out)
	}
	if got.ID != "b-1" || got.Question != msg.Question || len(got.Options) != 1 {
		t.Errorf("the JSON decodes to %+v, want the message back", got)
	}
}

// Whatever an agent sends, the cleaned text is valid UTF-8 with no control
// character and no bidi override left in it.
func FuzzCleanLine(f *testing.F) {
	for _, s := range []string{"plain", "\x1b[31mred", "\x1b]0;t\x07", "\u009b2J", "\u202e", "a\xffb", "\x1b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := cleanLine(s)
		if !utf8.ValidString(got) {
			t.Fatalf("cleanLine(%q) = %q, not valid UTF-8", s, got)
		}
		for _, r := range got {
			if dropped(r) {
				t.Fatalf("cleanLine(%q) = %q, which holds %U", s, got, r)
			}
		}
	})
}
