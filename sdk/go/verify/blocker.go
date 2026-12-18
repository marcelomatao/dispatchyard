package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of a broker's copy of a blocker, as version 2 of wait_for_answer's
// output schema sets them.
const (
	maxCustomerLen = 1024   // characters
	maxCopyTextLen = 262144 // characters; masking can make a text longer
	maxTimeLen     = 64     // bytes
	maxOptions     = 10
	maxEvidence    = 20
)

// Blocker is a broker's copy of a blocker, as version 2 of the
// wait_for_answer tool's output sends it: the content the answer's signature
// covers, masked, and its fingerprint in lower-case hex. Its id is the one
// raise_blocker returned.
type Blocker struct {
	Customer    string     `json:"customer"`
	Level       string     `json:"level"`
	Question    string     `json:"question"`
	Options     []string   `json:"options,omitempty"`
	HoldsUp     string     `json:"holds_up"`
	Evidence    []Evidence `json:"evidence,omitempty"`
	Fingerprint string     `json:"fingerprint"`
}

// Evidence is one piece of a blocker's evidence. SeenAt is RFC 3339; every
// digit of its fraction counts.
type Evidence struct {
	SeenAt string `json:"seen_at"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

// CheckBlocker checks the broker's copy b of blocker id: it refuses a copy
// not in its schema's form (Malformed) and one whose content does not have
// the fingerprint it gives (ChangedBlocker). It returns the fingerprint.
func CheckBlocker(id string, b Blocker) ([sha256.Size]byte, error) {
	var fp [sha256.Size]byte
	seen, err := b.check()
	if err != nil {
		return fp, err
	}
	fp = sha256.Sum256(b.fingerprintInput(id, seen))
	if hex.EncodeToString(fp[:]) != b.Fingerprint {
		return fp, refuse(ChangedBlocker, "the copy's content does not have the fingerprint it gives")
	}
	return fp, nil
}

// check checks b's form and returns its evidence times.
func (b Blocker) check() ([]time.Time, error) {
	switch {
	case !validLevel(b.Level):
		return nil, refuse(Malformed, "blocker level")
	case !validText(b.Customer, maxCustomerLen):
		return nil, refuse(Malformed, "blocker customer")
	case !validText(b.Question, maxCopyTextLen):
		return nil, refuse(Malformed, "blocker question")
	case !validText(b.HoldsUp, maxCopyTextLen):
		return nil, refuse(Malformed, "blocker holds_up")
	case b.Options != nil && (len(b.Options) == 0 || len(b.Options) > maxOptions):
		return nil, refuse(Malformed, "blocker options")
	case len(b.Evidence) > maxEvidence:
		return nil, refuse(Malformed, "blocker evidence")
	case len(b.Fingerprint) != 2*sha256.Size || strings.Trim(b.Fingerprint, "0123456789abcdef") != "":
		return nil, refuse(Malformed, "blocker fingerprint")
	}
	for i, o := range b.Options {
		if !validText(o, maxCopyTextLen) {
			return nil, refuse(Malformed, fmt.Sprintf("blocker option %d", i))
		}
	}
	seen := make([]time.Time, len(b.Evidence))
	for i, ev := range b.Evidence {
		t, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		switch {
		case err != nil || len(ev.SeenAt) > maxTimeLen:
			return nil, refuse(Malformed, fmt.Sprintf("blocker evidence %d seen_at", i))
		case !validText(ev.Text, maxCopyTextLen):
			return nil, refuse(Malformed, fmt.Sprintf("blocker evidence %d text", i))
		case ev.Source != "" && !validText(ev.Source, maxCopyTextLen):
			return nil, refuse(Malformed, fmt.Sprintf("blocker evidence %d source", i))
		}
		seen[i] = t
	}
	return seen, nil
}

// fingerprintInput is the encoding SPEC.md's fingerprint hashes.
func (b Blocker) fingerprintInput(id string, seen []time.Time) []byte {
	out := putStr(nil, "dispatchyard blocker fingerprint v1")
	for _, s := range []string{id, b.Customer, b.Level, b.Question, b.HoldsUp} {
		out = putStr(out, s)
	}
	out = putCount(out, len(b.Options))
	for _, o := range b.Options {
		out = putStr(out, o)
	}
	out = putCount(out, len(b.Evidence))
	for i, ev := range b.Evidence {
		out = putTime(out, seen[i])
		out = putStr(out, ev.Text)
		out = putStr(out, ev.Source)
	}
	return out
}

// validLevel reports whether s is a level, "A" to "D".
func validLevel(s string) bool { return len(s) == 1 && s[0] >= 'A' && s[0] <= 'D' }

// validText reports whether s is UTF-8 of 1 to most characters.
func validText(s string, most int) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && n > 0 && n <= most
}
