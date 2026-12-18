package answer

import (
	"fmt"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Limits of the blocker in version 2 of wait_for_answer's output, as its
// schema sets them. Masking can make a text longer than the agent sent it.
const (
	maxWireCustomerLen = 1024
	maxWireTextLen     = 262144
	maxWireTimeLen     = 64
)

// BlockerWire is a blocker as version 2 of the wait_for_answer tool's output
// sends it: the content an answer's fingerprint covers, as the broker
// recorded it (masked), and that fingerprint in lower-case hex. Its id is the
// output's blocker_id. See SPEC.md, "The blocker an answer covers".
type BlockerWire struct {
	Customer    string         `json:"customer"`
	Level       string         `json:"level"`
	Question    string         `json:"question"`
	Options     []string       `json:"options,omitempty"`
	HoldsUp     string         `json:"holds_up"`
	Evidence    []EvidenceWire `json:"evidence,omitempty"`
	Fingerprint string         `json:"fingerprint"`
}

// EvidenceWire is one piece of a BlockerWire's evidence. SeenAt keeps every
// digit of the nanoseconds, which the fingerprint covers.
type EvidenceWire struct {
	SeenAt string `json:"seen_at"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

// BlockerWireOf returns b in its wire form.
func BlockerWireOf(b blocker.Blocker) BlockerWire {
	w := BlockerWire{
		Customer: string(b.Customer), Level: b.Level.String(), Question: b.Question,
		Options: b.Options, HoldsUp: b.HoldsUp, Fingerprint: FingerprintOf(b).String(),
	}
	for _, ev := range b.Evidence {
		w.Evidence = append(w.Evidence, EvidenceWire{
			SeenAt: ev.SeenAt.UTC().Format(time.RFC3339Nano), Text: ev.Text, Source: ev.Source,
		})
	}
	return w
}

// ParseBlockerWire reads blocker id's content from its wire form, for
// Verify. It returns an error matching ErrMalformed for a form this package
// would not have written, and ErrChangedBlocker when the content's
// fingerprint, computed here, is not w's. Who raised the blocker, when and
// its deadline are not in the wire form, and are left zero.
//
// A matching fingerprint shows only that w is consistent; the agent checks
// too that the content is what it raised, apart from masked secrets.
func ParseBlockerWire(id string, w BlockerWire) (blocker.Blocker, error) {
	level, err := blocker.ParseLevel(w.Level)
	if err != nil {
		return blocker.Blocker{}, malformedf("level")
	}
	b := blocker.Blocker{
		ID: id, Customer: eventlog.CustomerID(w.Customer), Level: level,
		Question: w.Question, Options: w.Options, HoldsUp: w.HoldsUp,
	}
	switch {
	case !validText(w.Customer, maxWireCustomerLen):
		return blocker.Blocker{}, malformedf("customer")
	case !validText(w.Question, maxWireTextLen):
		return blocker.Blocker{}, malformedf("question")
	case !validText(w.HoldsUp, maxWireTextLen):
		return blocker.Blocker{}, malformedf("holds_up")
	case w.Options != nil && (len(w.Options) == 0 || len(w.Options) > blocker.MaxOptions):
		return blocker.Blocker{}, malformedf("options")
	case len(w.Evidence) > blocker.MaxEvidence:
		return blocker.Blocker{}, malformedf("evidence")
	case len(w.Fingerprint) != 2*len(Fingerprint{}) || strings.Trim(w.Fingerprint, "0123456789abcdef") != "":
		return blocker.Blocker{}, malformedf("fingerprint")
	}
	for i, o := range w.Options {
		if !validText(o, maxWireTextLen) {
			return blocker.Blocker{}, malformedf("option %d", i)
		}
	}
	for i, ev := range w.Evidence {
		seen, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		switch {
		case err != nil || len(ev.SeenAt) > maxWireTimeLen:
			return blocker.Blocker{}, malformedf("evidence %d seen_at", i)
		case !validText(ev.Text, maxWireTextLen):
			return blocker.Blocker{}, malformedf("evidence %d text", i)
		case ev.Source != "" && !validText(ev.Source, maxWireTextLen):
			return blocker.Blocker{}, malformedf("evidence %d source", i)
		}
		b.Evidence = append(b.Evidence, blocker.Evidence{SeenAt: seen, Text: ev.Text, Source: ev.Source})
	}
	if got := FingerprintOf(b).String(); got != w.Fingerprint {
		return blocker.Blocker{}, fmt.Errorf("%w: blocker %s's content has fingerprint %s, not %s",
			ErrChangedBlocker, id, got, w.Fingerprint)
	}
	return b, nil
}
