package verify

import (
	"crypto/ed25519"
	"slices"
	"time"
)

// How far ahead of the agent's clock an answer may be given, and how long
// it may hold at most.
const (
	maxClockSkew = time.Minute
	maxTTL       = 7 * 24 * time.Hour
)

// Answerer is who answered, as the broker signed it.
type Answerer struct {
	Kind     string // "person", "agent", "rule" or "judgment", the broker's model
	Issuer   string // an OpenID Connect issuer, "local", an agent token's issuer, or "dispatchyard"
	Subject  string // their subject there
	MaxLevel string // the highest level they could answer, "A" to "D"
}

// Verified is an answer that passed every check: the agent may act on it.
// Signature is the answer's token, the same for every delivery of the one
// answer; an agent that remembers it acts on the answer at most once.
type Verified struct {
	BlockerID    string
	Customer     string
	Level        string
	Option       string
	Text         string
	AnsweredBy   string
	Answerer     Answerer
	SignInMethod string
	SignInAt     time.Time
	AnsweredAt   time.Time
	ExpiresAt    time.Time
	KeyID        string
	Signature    string
}

// Check checks the answer a to blocker id, whose broker's copy is b, at the
// agent's time now, trusting keys only. It returns the answer only when
// every step of SPEC.md's "Checking an answer" passes, and otherwise a
// *Error saying why: the copy (CheckBlocker), then the answer's form
// (Malformed), its key (UnknownKey), its blocker (OtherBlocker,
// ChangedBlocker), its signature (BadSignature), its level (NotAllowed),
// its rules (Invalid) and its time (NotYetValid, Expired).
//
// The signature is checked over id, the copy's customer and the
// fingerprint computed from the copy, never the ones the token carries.
// The caller checks separately that the copy is what it raised
// (CheckRaised).
func Check(id string, b Blocker, a Answer, now time.Time, keys *Keys) (Verified, error) {
	fp, err := CheckBlocker(id, b)
	if err != nil {
		return Verified{}, err
	}
	tk, err := parse(a)
	if err != nil {
		return Verified{}, err
	}
	pub, ok := keys.lookup(tk.keyID)
	switch {
	case !ok:
		return Verified{}, refuse(UnknownKey, "key "+tk.keyID)
	case tk.blockerID != id || tk.customer != b.Customer:
		return Verified{}, refuse(OtherBlocker, "the answer names blocker "+tk.blockerID)
	case tk.fingerprint != fp:
		return Verified{}, refuse(ChangedBlocker, "the answer is to another version of the blocker")
	case !ed25519.Verify(pub, signedBytes(id, b.Customer, fp, a, tk), tk.signature):
		return Verified{}, refuse(BadSignature, "key "+tk.keyID)
	case a.Level != b.Level || !mayAnswer(tk.kind, tk.maxLevel, a.Level):
		return Verified{}, refuse(NotAllowed, "a "+tk.kind+" up to level "+tk.maxLevel+
			", at level "+a.Level+" of a level "+b.Level+" blocker")
	}
	if err := checkRules(b, a, tk); err != nil {
		return Verified{}, err
	}
	if tk.answeredAt.Sub(now) > maxClockSkew {
		return Verified{}, refuse(NotYetValid, "answered at "+a.AnsweredAt)
	}
	if !now.Before(tk.expiresAt) {
		return Verified{}, refuse(Expired, "at "+a.ExpiresAt)
	}
	return Verified{
		BlockerID: id, Customer: b.Customer, Level: a.Level, Option: a.Option, Text: a.Text,
		AnsweredBy: a.AnsweredBy, Answerer: Answerer{
			Kind: tk.kind, Issuer: tk.issuer, Subject: tk.subject, MaxLevel: tk.maxLevel,
		},
		SignInMethod: tk.method, SignInAt: tk.signInAt, AnsweredAt: tk.answeredAt, ExpiresAt: tk.expiresAt,
		KeyID: tk.keyID, Signature: a.Signature,
	}, nil
}

// signedBytes is the encoding SPEC.md says the broker signs, built from the
// agent's own blocker id, customer and fingerprint.
func signedBytes(id, customer string, fp [32]byte, a Answer, tk token) []byte {
	out := putStr(nil, "dispatchyard answer signature v1")
	for _, s := range []string{
		tk.keyID, id, customer, string(fp[:]), a.Level, a.Option, a.Text, a.AnsweredBy,
		tk.kind, tk.issuer, tk.subject, tk.maxLevel, tk.method, tk.signInAtRaw, a.AnsweredAt, a.ExpiresAt,
	} {
		out = putStr(out, s)
	}
	return out
}

// kindMayAnswer reports whether an answerer of kind may answer level at
// all: the level limits, fixed in the broker's code. A person may answer
// every level, a manager agent C, a rule A, and the broker's model A and B.
func kindMayAnswer(kind, level string) bool {
	switch level {
	case "A":
		return kind == kindPerson || kind == kindModel || kind == kindRule
	case "B":
		return kind == kindPerson || kind == kindModel
	case "C":
		return kind == kindPerson || kind == kindAgent
	case "D":
		return kind == kindPerson
	}
	return false
}

// mayAnswer reports whether an answerer of kind whose highest level is upTo
// may answer level: its kind may, upTo is no higher than its kind may hold,
// and level is no higher than upTo. Levels compare as letters.
func mayAnswer(kind, upTo, level string) bool {
	ceiling := map[string]string{kindPerson: "D", kindAgent: "C", kindRule: "A", kindModel: "B"}[kind]
	return kindMayAnswer(kind, level) && upTo <= ceiling && level <= upTo
}

// checkRules applies the rules the broker signs by to a signed answer, so
// one it should never have signed is refused all the same.
func checkRules(b Blocker, a Answer, tk token) error {
	switch {
	case !slices.Contains(ways[tk.kind], tk.method):
		return refuse(Invalid, "a "+tk.kind+" may not sign in by "+tk.method)
	case tk.signInAt.IsZero() || tk.signInAt.Sub(tk.answeredAt) > maxClockSkew:
		return refuse(Invalid, "the sign-in is after the answer")
	case a.Option != "" && !slices.Contains(b.Options, a.Option):
		return refuse(Invalid, "the option is not one the blocker offers")
	}
	if ttl := tk.expiresAt.Sub(tk.answeredAt); ttl < time.Second || ttl > maxTTL {
		return refuse(Invalid, "the answer holds for "+ttl.String())
	}
	return nil
}
