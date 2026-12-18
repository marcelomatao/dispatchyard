package verify

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Raised is the content of a raise_blocker call: what the agent asked.
type Raised struct {
	Question string     `json:"question"`
	Options  []string   `json:"options,omitempty"`
	HoldsUp  string     `json:"holds_up"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Level    string     `json:"level"`
}

// marker is a secret the broker masked, as SPEC.md writes it.
var marker = regexp.MustCompile(`\[masked:[a-z0-9-]+\]`)

// CheckRaised checks that the broker's copy b of a blocker is what the
// agent raised as r, apart from the secrets the broker masked, and refuses
// it as ChangedBlocker otherwise: the same level, the same options and
// evidence in the same order, each evidence time the same instant, and each
// text the same except where a marker [masked:<kind>] stands for one or
// more characters of what was raised. Call CheckBlocker on b first.
//
// The agent cannot tell from a marker what it hid, so this catches a copy
// that says something else, not a broker that masks too much.
func CheckRaised(r Raised, b Blocker) error {
	switch {
	case r.Level != b.Level:
		return refuse(ChangedBlocker, "the copy's level is not the level raised")
	case !matchesMasked(r.Question, b.Question):
		return refuse(ChangedBlocker, "the copy's question is not the question raised")
	case !matchesMasked(r.HoldsUp, b.HoldsUp):
		return refuse(ChangedBlocker, "the copy's holds_up is not what was raised")
	case len(r.Options) != len(b.Options):
		return refuse(ChangedBlocker, "the copy has another number of options")
	case len(r.Evidence) != len(b.Evidence):
		return refuse(ChangedBlocker, "the copy has another number of evidence items")
	}
	for i, o := range r.Options {
		if !matchesMasked(o, b.Options[i]) {
			return refuse(ChangedBlocker, fmt.Sprintf("the copy's option %d is not the option raised", i))
		}
	}
	for i, ev := range r.Evidence {
		got := b.Evidence[i]
		raised, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		if err != nil {
			return refuse(ChangedBlocker, fmt.Sprintf("evidence %d was raised with a time that is not RFC 3339", i))
		}
		recorded, err := time.Parse(time.RFC3339Nano, got.SeenAt)
		switch {
		case err != nil || !raised.Equal(recorded):
			return refuse(ChangedBlocker, fmt.Sprintf("the copy's evidence %d was seen at another time", i))
		case !matchesMasked(ev.Text, got.Text):
			return refuse(ChangedBlocker, fmt.Sprintf("the copy's evidence %d text is not what was raised", i))
		case (ev.Source == "") != (got.Source == "") || !matchesMasked(ev.Source, got.Source):
			return refuse(ChangedBlocker, fmt.Sprintf("the copy's evidence %d source is not what was raised", i))
		}
	}
	return nil
}

// matchesMasked reports whether recorded is raised with zero or more parts
// of one or more characters each replaced by a marker. Each marker stands
// for any text, so taking each literal part at its leftmost place after the
// one before finds a match whenever there is one.
func matchesMasked(raised, recorded string) bool {
	locs := marker.FindAllStringIndex(recorded, -1)
	if len(locs) == 0 {
		return raised == recorded
	}
	parts := make([]string, 0, len(locs)+1)
	prev := 0
	for _, l := range locs {
		parts = append(parts, recorded[prev:l[0]])
		prev = l[1]
	}
	parts = append(parts, recorded[prev:])
	if !strings.HasPrefix(raised, parts[0]) {
		return false
	}
	pos := len(parts[0])
	for _, p := range parts[1 : len(parts)-1] {
		// The marker before p stands for at least one character.
		if pos+1 > len(raised) {
			return false
		}
		i := strings.Index(raised[pos+1:], p)
		if i < 0 {
			return false
		}
		pos += 1 + i + len(p)
	}
	last := parts[len(parts)-1]
	return len(raised)-len(last) >= pos+1 && strings.HasSuffix(raised, last)
}
