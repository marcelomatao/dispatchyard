package answer

import (
	"crypto/ed25519"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// signatureDomain starts the signed bytes; see SPEC.md.
const signatureDomain = "dispatchyard answer signature v1"

// timeLayout is the one form of an answer's times: RFC 3339, UTC, whole
// seconds, so a client signs the string it was given.
const timeLayout = "2006-01-02T15:04:05Z"

// Request asks the broker to sign an answer to Blocker, as Raise or Open
// returned it. TTL is how long the answer holds; zero means DefaultTTL.
type Request struct {
	Blocker blocker.Blocker
	Option  string
	Text    string
	By      Answerer
	SignIn  SignIn
	TTL     time.Duration
}

// Sign checks req, masks the secrets in its text and returns the answer
// signed, answered at now in whole seconds. It returns an error matching
// ErrInvalid for a request that breaks a rule, and ErrNotAllowed when the
// answerer may not answer the blocker's level.
func (s *Signer) Sign(req Request, now time.Time) (Answer, error) {
	b, now := req.Blocker, now.UTC()
	if err := checkBlocker(b); err != nil {
		return Answer{}, err
	}
	text := mask.Mask(req.Text)
	if err := checkChoice(b.Options, req.Option, text); err != nil {
		return Answer{}, err
	}
	if err := req.By.check(req.SignIn, now); err != nil {
		return Answer{}, err
	}
	if !req.By.mayAnswer(b.Level) {
		return Answer{}, fmt.Errorf("%w: %s %s", ErrNotAllowed, req.By.Kind, b.Level)
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}
	if ttl < time.Second || ttl > MaxTTL {
		return Answer{}, invalidf("the time to live is not between a second and %v", MaxTTL)
	}
	at := now.Truncate(time.Second)
	a := Answer{
		BlockerID: b.ID, Customer: b.Customer, Fingerprint: FingerprintOf(b), Level: b.Level,
		Option: req.Option, Text: text, By: req.By,
		SignIn:     SignIn{Method: req.SignIn.Method, At: req.SignIn.At.UTC().Truncate(time.Second)},
		AnsweredAt: at, ExpiresAt: at.Add(ttl).Truncate(time.Second), KeyID: s.id,
	}
	a.Signature = ed25519.Sign(s.key, a.signedBytes())
	return a, nil
}

// signedBytes is the encoding the signature covers; see SPEC.md.
func (a Answer) signedBytes() []byte {
	out := appendStr(nil, signatureDomain)
	for _, s := range []string{
		a.KeyID, a.BlockerID, string(a.Customer), string(a.Fingerprint[:]), a.Level.String(),
		a.Option, a.Text, a.By.Name, a.By.Kind.String(), a.By.Issuer, a.By.Subject,
		a.By.MaxLevel.String(), a.SignIn.Method.String(), formatTime(a.SignIn.At),
		formatTime(a.AnsweredAt), formatTime(a.ExpiresAt),
	} {
		out = appendStr(out, s)
	}
	return out
}

func formatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}
