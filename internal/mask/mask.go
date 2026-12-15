// Package mask finds secrets in text, such as API keys, tokens, private keys
// and passwords, and replaces each with a marker naming its kind, so the text
// can be logged or stored. It knows the shapes of common keys and tokens and
// the usual ways a secret is assigned (password=, "token": and the like); it
// cannot know a secret with no recognisable shape or context.
package mask

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// rule finds one kind of secret.
type rule struct {
	kind string
	re   *regexp.Regexp
	// groups are the submatches that may hold the secret; the first one that
	// took part in the match is masked. Empty means the whole match.
	groups []int
	// accept, when set, may refuse a match that is only shaped like a secret.
	accept func(s string, m []int) bool
}

// span is a part of the text to replace with the marker for kind.
type span struct {
	start, end int
	kind       string
}

// The value of an assignment: double quoted, single quoted, or a bare word.
const _value = `(?:"([^"\r\n]*)"|'([^'\r\n]*)'|([^\s"',;&\]}]+))`

// The rules, most specific first: where two find the same text, the earlier
// one names it.
var _rules = []rule{
	{
		kind: "private-key",
		re: regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?` +
			`(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`),
	},
	{kind: "jwt", re: regexp.MustCompile(`\beyJ[\w-]{8,}\.eyJ[\w-]{8,}\.[\w-]*`)},
	{kind: "aws-access-key-id", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{
		kind: "aws-secret-key",
		re: regexp.MustCompile(`(?i)\b(?:aws_?)?secret_?(?:access_?)?key["']?` +
			`[ \t]*[:=][ \t]*["']?([A-Za-z0-9/+=]{40,})`),
		groups: []int{1},
	},
	{
		kind: "github-token",
		re:   regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,255}\b|github_pat_\w{36,255})`),
	},
	{kind: "anthropic-key", re: regexp.MustCompile(`\bsk-ant-[\w-]{20,}`)},
	{
		kind:   "openai-key",
		re:     regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[\w-]{20,}`),
		accept: hasDigit,
	},
	{kind: "slack-token", re: regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{kind: "google-api-key", re: regexp.MustCompile(`\bAIza[\w-]{35,}`)},
	{kind: "stripe-key", re: regexp.MustCompile(`\b[rs]k_(?:live|test)_[0-9A-Za-z]{10,}`)},
	{
		kind: "bearer-token",
		re: regexp.MustCompile(`(?i)\bauthorization["']?[ \t]*[:=][ \t]*["']?` +
			`bearer[ \t]+([\w.~+/-]+=*)`),
		groups: []int{1},
	},
	{
		kind: "basic-auth",
		re: regexp.MustCompile(`(?i)\bauthorization["']?[ \t]*[:=][ \t]*["']?` +
			`basic[ \t]+([A-Za-z0-9+/]+=*)`),
		groups: []int{1},
	},
	{
		kind:   "url-password",
		re:     regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^:@/\s]*:([^/\s]+)@`),
		groups: []int{1},
	},
	assignment("password", `password|passwd|passphrase`),
	assignment("credential", `secret|token|api[_-]?key|apikey|access[_-]?key|`+
		`private[_-]?key|secret[_-]?key|credentials?`),
}

// _marker matches a marker that Mask wrote, or text shaped like one.
var _marker = regexp.MustCompile(`\[masked:[a-z0-9-]+\]`)

// Mask returns s with every secret it recognises replaced by a marker naming
// its kind, such as [masked:github-token]. The text around a secret, such as
// the key of an assignment or the user and host of a URL, is kept. Markers
// already in s are left alone, so Mask(Mask(s)) == Mask(s).
func Mask(s string) string {
	// Masking one secret can change what is around another (a word boundary,
	// the rest of an assignment), so repeat until nothing changes. Every round
	// that changes s turns at least one byte outside a marker into a marker,
	// so the loop ends.
	for {
		next := maskOnce(s)
		if next == s {
			return s
		}
		s = next
	}
}

// assignment builds the rule for a key=value style secret whose key ends in
// one of the words matched by key.
func assignment(kind, key string) rule {
	return rule{
		kind: kind,
		re: regexp.MustCompile(`(?i)\b([\w.-]*(?:` + key + `))(["']?)` +
			`([ \t]*(?:=>|[:=])[ \t]*)` + _value),
		groups: []int{4, 5, 6},
		accept: plausibleValue,
	}
}

// maskOnce runs every rule over s once and masks what they find. Text that
// is already a marker, or that an earlier rule masked, is not masked again;
// a match that covers only part of it has the rest masked.
func maskOnce(s string) string {
	covered := make([]bool, len(s))
	for _, m := range _marker.FindAllStringIndex(s, -1) {
		for i := m[0]; i < m[1]; i++ {
			covered[i] = true
		}
	}
	var spans []span
	for _, r := range _rules {
		for _, m := range r.re.FindAllStringSubmatchIndex(s, -1) {
			if r.accept != nil && !r.accept(s, m) {
				continue
			}
			start, end := secret(r, m)
			// Mask each run of bytes in the secret that is not covered yet.
			for i := start; i < end; i++ {
				if covered[i] {
					continue
				}
				n := len(spans)
				if n == 0 || spans[n-1].end != i || spans[n-1].kind != r.kind {
					spans = append(spans, span{start: i, end: i, kind: r.kind})
					n++
				}
				spans[n-1].end = i + 1
				covered[i] = true
			}
		}
	}
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(s[last:sp.start])
		b.WriteString("[masked:" + sp.kind + "]")
		last = sp.end
	}
	b.WriteString(s[last:])
	return b.String()
}

// secret returns where the secret is in the match m of rule r.
func secret(r rule, m []int) (start, end int) {
	for _, g := range r.groups {
		if m[2*g] >= 0 {
			return m[2*g], m[2*g+1]
		}
	}
	if len(r.groups) > 0 {
		return 0, 0
	}
	return m[0], m[1]
}

// plausibleValue refuses an assignment that reads as prose rather than a
// secret: an unquoted key and a bare word after a colon, as in
// "invalid token: expired".
func plausibleValue(s string, m []int) bool {
	sep := strings.TrimSpace(s[m[6]:m[7]])
	if sep != ":" || m[4] != m[5] || m[12] < 0 {
		return true
	}
	notLetter := func(r rune) bool { return !unicode.IsLetter(r) }
	return strings.IndexFunc(s[m[12]:m[13]], notLetter) >= 0
}

// hasDigit refuses a match with no digit in it: a random key has some, a
// hyphenated name does not.
func hasDigit(s string, m []int) bool {
	return strings.IndexFunc(s[m[0]:m[1]], unicode.IsDigit) >= 0
}
