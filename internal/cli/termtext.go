package cli

import (
	"strings"
	"unicode/utf8"
)

// The escape character, and the 7-bit forms of what may follow it.
const (
	esc = 0x1b
	bel = 0x07
)

// cleanLine returns agent text made safe to print on one line of a
// terminal: escape sequences and control characters removed, line breaks
// and tabs turned into spaces, bidi overrides removed and invalid UTF-8
// replaced. Agent text is hostile: without this an agent could move the
// cursor, rewrite what the operator reads or set the window's title.
func cleanLine(s string) string { return clean(s, false) }

// cleanBlock is cleanLine that keeps line breaks, for text shown on lines
// of its own.
func cleanBlock(s string) string { return clean(s, true) }

func clean(s string, keepNewlines bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == esc:
			i = skipEscape(s, i+1)
			continue
		case r == '\n' && keepNewlines:
			b.WriteByte('\n')
		case r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r == utf8.RuneError && size <= 1:
			b.WriteRune(utf8.RuneError)
		case dropped(r):
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// dropped reports whether r is left out of cleaned text: a C0 or C1
// control, DEL, or a bidi embedding, override or isolate, which can make
// text read differently from what it holds.
func dropped(r rune) bool {
	switch {
	case r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// skipEscape returns the index after the escape sequence whose ESC is just
// before s[i]: a control sequence (CSI) up to its final byte, a control
// string (OSC, DCS, SOS, PM, APC) up to its terminator, or another escape,
// its intermediate bytes and its final byte. A sequence cut off by the end
// of s runs to the end.
func skipEscape(s string, i int) int {
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		for i++; i < len(s); i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return i + 1
			}
		}
		return i
	case ']', 'P', 'X', '^', '_':
		return skipControlString(s, i+1)
	}
	for ; i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f; i++ {
	}
	if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipControlString returns the index after the terminator of the control
// string that starts at s[i]: BEL, ESC \ or the 8-bit ST.
func skipControlString(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == bel || r == 0x9c:
			return i + size
		case r == esc && i+1 < len(s) && s[i+1] == '\\':
			return i + 2
		}
		i += size
	}
	return i
}
