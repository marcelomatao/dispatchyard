package answer

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// fingerprintDomain starts the fingerprint's input, so the hash cannot equal
// one taken over any other encoding, and names its version.
const fingerprintDomain = "dispatchyard blocker fingerprint v1"

// Fingerprint is the SHA-256 hash of a blocker's content: what the person
// answering it saw.
type Fingerprint [sha256.Size]byte

// FingerprintOf returns the fingerprint of b: its id, customer and level, and
// its question, what it holds up, its options and its evidence, masked, as
// Raise and Open return them. Who raised it, when and its deadline are left
// out: they are not what the answer is about.
func FingerprintOf(b blocker.Blocker) Fingerprint {
	return sha256.Sum256(fingerprintInput(b))
}

// String returns the fingerprint in lower-case hex.
func (f Fingerprint) String() string { return hex.EncodeToString(f[:]) }

// fingerprintInput is the encoding the fingerprint hashes; see SPEC.md.
func fingerprintInput(b blocker.Blocker) []byte {
	out := appendStr(nil, fingerprintDomain)
	out = appendStr(out, b.ID)
	out = appendStr(out, string(b.Customer))
	out = appendStr(out, b.Level.String())
	out = appendStr(out, b.Question)
	out = appendStr(out, b.HoldsUp)
	out = appendCount(out, len(b.Options))
	for _, o := range b.Options {
		out = appendStr(out, o)
	}
	out = appendCount(out, len(b.Evidence))
	for _, ev := range b.Evidence {
		out = appendTime(out, ev.SeenAt)
		out = appendStr(out, ev.Text)
		out = appendStr(out, ev.Source)
	}
	return out
}
