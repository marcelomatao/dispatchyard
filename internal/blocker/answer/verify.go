package answer

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// Errors from Verify. Any error from Verify means: do not act on the answer.
var (
	// ErrUnknownKey is returned for an answer signed by a key not trusted.
	ErrUnknownKey = errors.New("answer: signed by a key that is not trusted")
	// ErrBadSignature is returned for a signature that does not verify over
	// the answer and the blocker as the checker knows it.
	ErrBadSignature = errors.New("answer: the signature does not verify")
	// ErrOtherBlocker is returned for an answer to another blocker.
	ErrOtherBlocker = errors.New("answer: the answer is to another blocker")
	// ErrChangedBlocker is returned when the blocker's content is not the
	// content that was answered.
	ErrChangedBlocker = errors.New("answer: the blocker is not the version that was answered")
	// ErrExpired is returned at or after the answer's expiry.
	ErrExpired = errors.New("answer: expired")
	// ErrNotYetValid is returned for an answer given after the checker's
	// time, beyond MaxClockSkew.
	ErrNotYetValid = errors.New("answer: given after the checker's time")
)

// Verify checks that a is the broker's answer to b, the blocker as the
// checker knows it, at the time now. It returns nil only when a was signed by
// a key in keys over b's id, customer and content, every field of a is as
// signed, the answerer could answer b's level (KindMayAnswer and
// role.MayAnswer), and now is before the expiry. It returns an error matching ErrUnknownKey,
// ErrOtherBlocker, ErrChangedBlocker, ErrBadSignature, ErrNotAllowed,
// ErrInvalid, ErrNotYetValid or ErrExpired otherwise.
//
// The signature is checked over b's id, customer and fingerprint, never the
// ones a carries, so an answer moved to another blocker or version fails it
// even where the comparisons before it would not catch the move.
func Verify(a Answer, b blocker.Blocker, now time.Time, keys *Keys) error {
	if keys == nil {
		return fmt.Errorf("%w: no keys are trusted", ErrUnknownKey)
	}
	pub, ok := keys.lookup(a.KeyID)
	if !ok {
		return fmt.Errorf("%w: key %q", ErrUnknownKey, a.KeyID)
	}
	if a.BlockerID != b.ID || a.Customer != b.Customer {
		return fmt.Errorf("%w: answer to %q, checked against %q", ErrOtherBlocker, a.BlockerID, b.ID)
	}
	fp := FingerprintOf(b)
	if a.Fingerprint != fp {
		return fmt.Errorf("%w: blocker %s", ErrChangedBlocker, b.ID)
	}
	signed := a
	signed.BlockerID, signed.Customer, signed.Fingerprint = b.ID, b.Customer, fp
	if len(a.Signature) != ed25519.SignatureSize || !ed25519.Verify(pub, signed.signedBytes(), a.Signature) {
		return fmt.Errorf("%w: key %q, blocker %s", ErrBadSignature, a.KeyID, b.ID)
	}
	if a.Level != b.Level || !a.By.mayAnswer(a.Level) {
		return fmt.Errorf("%w: a %s that may answer up to %s, at level %s of a level %s blocker",
			ErrNotAllowed, a.By.Kind, a.By.MaxLevel, a.Level, b.Level)
	}
	if err := checkSigned(a, b); err != nil {
		return err
	}
	if a.AnsweredAt.Sub(now) > MaxClockSkew {
		return fmt.Errorf("%w: answered at %s", ErrNotYetValid, formatTime(a.AnsweredAt))
	}
	if !now.Before(a.ExpiresAt) {
		return fmt.Errorf("%w: at %s", ErrExpired, formatTime(a.ExpiresAt))
	}
	return nil
}

// checkSigned applies Sign's rules to a signed answer, so one the broker
// should never have signed is refused all the same.
func checkSigned(a Answer, b blocker.Blocker) error {
	if err := a.By.check(a.SignIn, a.AnsweredAt); err != nil {
		return err
	}
	if err := checkChoice(b.Options, a.Option, a.Text); err != nil {
		return err
	}
	if ttl := a.ExpiresAt.Sub(a.AnsweredAt); ttl < time.Second || ttl > MaxTTL {
		return invalidf("the answer holds for %v, not between a second and %v", ttl, MaxTTL)
	}
	return nil
}
