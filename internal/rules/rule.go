package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// Limits of a rule file. A rule's own fields have the limits of the
// blocker fields they are compared with.
const (
	MaxFileSize  = 1 << 20 // bytes
	MaxRules     = 256     // in one file, and in force or waiting for one customer
	MaxReasonLen = 500     // characters
)

// ErrInvalid is returned for a rule or a rule file that breaks the format.
// Its message names every problem found and where it is.
var ErrInvalid = errors.New("rules: invalid rule")

// Rule answers one kind of blocker in one repository.
type Rule struct {
	// Kind and Repo are the blocker's own, compared exactly.
	Kind string `json:"kind"`
	Repo string `json:"repo"`
	// Options are what the blocker must offer: these and no others, in any
	// order.
	Options []string `json:"options"`
	// Answer is the option the rule chooses, and Policy what chooses it for
	// each blocker instead. A rule has one of them.
	Answer string  `json:"answer,omitempty"`
	Policy *Policy `json:"policy,omitempty"`
	// Reason is shown with the answer. It may be empty.
	Reason string `json:"reason,omitempty"`
}

var (
	fileKeys = []string{"rules"}
	ruleKeys = []string{"kind", "repo", "options", "answer", "policy", "reason"}
)

// ParseFile reads a rule file: a JSON object with one key, "rules", that
// lists objects with the keys of Rule, all required but "reason", and one of
// "answer" and "policy". Keys
// match exactly, an unknown one is an error, and no two rules are for the
// same kind and repository. On error, which matches ErrInvalid and names
// every problem, it returns no rule.
func ParseFile(b []byte) ([]Rule, error) {
	if len(b) > MaxFileSize {
		return nil, invalidf("the file is over %d bytes", MaxFileSize)
	}
	// encoding/json matches keys without regard to case and replaces bytes
	// that are not UTF-8, so both are checked first.
	if !utf8.Valid(b) {
		return nil, invalidf("the file is not UTF-8")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return nil, invalidf("the file is not a JSON object: %w", err)
	}
	if err := checkKeys("the file", top, fileKeys); err != nil {
		return nil, err
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(top["rules"], &entries); err != nil || len(entries) == 0 {
		return nil, invalidf(`"rules" is not a list of one or more objects`)
	}
	if len(entries) > MaxRules {
		return nil, invalidf("the file has %d rules, over %d", len(entries), MaxRules)
	}
	var probs []error
	rules := make([]Rule, len(entries))
	for i, e := range entries {
		where := fmt.Sprintf("rule %d", i+1)
		if err := checkKeys(where, e, ruleKeys); err != nil {
			probs = append(probs, err)
			continue
		}
		if err := rules[i].read(e); err != nil {
			probs = append(probs, fmt.Errorf("%s: %w", where, err))
			continue
		}
		if j := slices.IndexFunc(rules[:i], rules[i].sameScope); j >= 0 {
			probs = append(probs, invalidf("%s: rule %d is for the same kind and repo", where, j+1))
		}
	}
	if len(probs) > 0 {
		return nil, errors.Join(probs...)
	}
	return rules, nil
}

// read fills r from one entry of a file and checks it.
func (r *Rule) read(entry map[string]json.RawMessage) error {
	b, err := json.Marshal(entry)
	if err != nil {
		return invalidf("%w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(r); err != nil {
		return invalidf("%w", err)
	}
	return r.Check()
}

// Check reports every problem of r, as an error matching ErrInvalid.
func (r Rule) Check() error {
	var probs []error
	bad := func(format string, args ...any) { probs = append(probs, invalidf(format, args...)) }
	if !blocker.ValidKind(r.Kind) {
		bad("kind is not 1 to %d lower-case letters, digits and -", blocker.MaxKindLen)
	}
	texts := []struct {
		name, v string
		most    int
	}{{"repo", r.Repo, blocker.MaxRepoLen}}
	for i, o := range r.Options {
		texts = append(texts, struct {
			name, v string
			most    int
		}{fmt.Sprintf("option %d", i+1), o, blocker.MaxOptionLen})
		if slices.Contains(r.Options[:i], o) {
			bad("option %d repeats another", i+1)
		}
	}
	if r.Reason != "" {
		texts = append(texts, struct {
			name, v string
			most    int
		}{"reason", r.Reason, MaxReasonLen})
	}
	for _, t := range texts {
		if msg := badText(t.v, t.most); msg != "" {
			bad("%s %s", t.name, msg)
		}
	}
	if n := len(r.Options); n < blocker.MinOptions || n > blocker.MaxOptions {
		bad("it lists %d options, want %d to %d", n, blocker.MinOptions, blocker.MaxOptions)
	}
	switch {
	case r.Policy != nil && r.Answer != "":
		bad("it has both an answer and a policy")
	case r.Policy != nil:
		if msg := r.Policy.Check(); msg != "" {
			bad("its policy %s", msg)
		}
	case !slices.Contains(r.Options, r.Answer):
		bad("answer is not one of its options")
	}
	return errors.Join(probs...)
}

// Covers reports whether r is for b: the same kind and repository, and the
// same options in any order. It does not look at b's level.
func (r Rule) Covers(b blocker.Blocker) bool {
	return r.Kind != "" && r.Repo != "" && r.Kind == b.Kind && r.Repo == b.Repo && sameSet(r.Options, b.Options)
}

// Equal reports whether r and o say the same, whatever their options' order.
func (r Rule) Equal(o Rule) bool {
	samePolicy := r.Policy == o.Policy || r.Policy != nil && o.Policy != nil && *r.Policy == *o.Policy
	return r.sameScope(o) && r.Answer == o.Answer && samePolicy && r.Reason == o.Reason && sameSet(r.Options, o.Options)
}

func (r Rule) sameScope(o Rule) bool { return r.Kind == o.Kind && r.Repo == o.Repo }

func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// badText says what is wrong with a rule's text, or "" for nothing. A
// blocker's text is masked before a rule sees it, so a text the mask would
// change could match nothing, and must not be kept.
func badText(s string, most int) string {
	switch {
	case s == "":
		return "is not set"
	case utf8.RuneCountInString(s) > most:
		return fmt.Sprintf("is over %d characters", most)
	case !utf8.ValidString(s):
		return "is not UTF-8"
	case strings.ContainsFunc(s, unseen):
		return "holds a control or format character"
	case mask.Mask(s) != s:
		return "holds what looks like a secret"
	}
	return ""
}

// unseen reports whether r is a control or a format character, which a page
// does not show: a person confirms a rule by what they read.
func unseen(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

func checkKeys(where string, obj map[string]json.RawMessage, known []string) error {
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		if !slices.Contains(known, k) {
			return invalidf("%s: unknown key %q; the keys are %s", where, k, strings.Join(known, ", "))
		}
	}
	return nil
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}
