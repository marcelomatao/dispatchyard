package answer

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

func testKeys(t *testing.T) *Keys {
	t.Helper()
	keys, err := NewKeys(testSigner(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// resign signs a as s would, whatever its fields: what a broker with a bug,
// or a thief of its key, could produce.
func resign(s *Signer, a Answer) Answer {
	a.KeyID = s.KeyID()
	a.Signature = ed25519.Sign(s.key, a.signedBytes())
	return a
}

func TestVerifyAcceptsTheBrokersAnswer(t *testing.T) {
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	keys := testKeys(t)
	for name, now := range map[string]time.Time{
		"when answered":           testNow,
		"just before it expires":  a.ExpiresAt.Add(-time.Nanosecond),
		"by a clock a bit behind": testNow.Add(-MaxClockSkew),
	} {
		t.Run(name, func(t *testing.T) {
			if err := Verify(a, testBlocker(), now, keys); err != nil {
				t.Errorf("Verify: %v", err)
			}
		})
	}
	t.Run("through the wire", func(t *testing.T) {
		w, err := ParseWire(a.Wire())
		if err != nil {
			t.Fatal(err)
		}
		if err := Verify(w, testBlocker(), testNow, keys); err != nil {
			t.Errorf("Verify: %v", err)
		}
	})
}

func TestVerifyRefusesAForgedSignature(t *testing.T) {
	s, other := testSigner(t), otherSigner(t)
	good := mustSign(t, s, testRequest(), testNow)
	tests := map[string]struct {
		answer Answer
		want   error
	}{
		"a flipped bit": {func() Answer {
			a := good
			a.Signature = append([]byte(nil), a.Signature...)
			a.Signature[10] ^= 1
			return a
		}(), ErrBadSignature},
		"a short signature": {func() Answer { a := good; a.Signature = a.Signature[:63]; return a }(), ErrBadSignature},
		"no signature":      {func() Answer { a := good; a.Signature = nil; return a }(), ErrBadSignature},
		"another key under the trusted key's id": {func() Answer {
			a := resign(other, good)
			a.KeyID = s.KeyID()
			return a
		}(), ErrBadSignature},
		"a key not trusted": {resign(other, good), ErrUnknownKey},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if err := Verify(tc.answer, testBlocker(), testNow, testKeys(t)); !errors.Is(err, tc.want) {
				t.Errorf("Verify: %v, want %v", err, tc.want)
			}
		})
	}
	if err := Verify(good, testBlocker(), testNow, nil); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Verify with no keys: %v, want ErrUnknownKey", err)
	}
}

// Any signed field changed after signing breaks the signature.
func TestVerifyRefusesAChangedAnswer(t *testing.T) {
	good := mustSign(t, testSigner(t), testRequest(), testNow)
	changes := map[string]func(*Answer){
		"option":        func(a *Answer) { a.Option = "no" },
		"no option":     func(a *Answer) { a.Option = "" },
		"text":          func(a *Answer) { a.Text = "wait" },
		"level":         func(a *Answer) { a.Level = blocker.LevelB },
		"answered by":   func(a *Answer) { a.By.Name = "bob@example.com" },
		"kind":          func(a *Answer) { a.By.Kind = ManagerAgent },
		"issuer":        func(a *Answer) { a.By.Issuer = "https://evil.example.com" },
		"subject":       func(a *Answer) { a.By.Subject = "user-456" },
		"max level":     func(a *Answer) { a.By.MaxLevel = blocker.LevelC },
		"method":        func(a *Answer) { a.SignIn.Method = LocalSocket },
		"sign-in time":  func(a *Answer) { a.SignIn.At = a.SignIn.At.Add(time.Second) },
		"answered at":   func(a *Answer) { a.AnsweredAt = a.AnsweredAt.Add(time.Second) },
		"expiry pushed": func(a *Answer) { a.ExpiresAt = a.ExpiresAt.Add(time.Hour) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			a := good
			change(&a)
			if err := Verify(a, testBlocker(), testNow, testKeys(t)); !errors.Is(err, ErrBadSignature) {
				t.Errorf("Verify: %v, want ErrBadSignature", err)
			}
		})
	}
}

// An answer to one blocker does not answer another, even one with the same
// content, nor the same blocker in another customer.
func TestVerifyRefusesAnAnswerMovedToAnotherBlocker(t *testing.T) {
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	other := testBlocker()
	other.ID = "blk_2"
	if err := Verify(a, other, testNow, testKeys(t)); !errors.Is(err, ErrOtherBlocker) {
		t.Errorf("Verify against another blocker: %v, want ErrOtherBlocker", err)
	}
	otherCustomer := testBlocker()
	otherCustomer.Customer = "globex"
	if err := Verify(a, otherCustomer, testNow, testKeys(t)); !errors.Is(err, ErrOtherBlocker) {
		t.Errorf("Verify in another customer: %v, want ErrOtherBlocker", err)
	}
	// Rewriting the token's blocker id to match does not help.
	moved := a
	moved.BlockerID = "blk_2"
	moved.Fingerprint = FingerprintOf(other)
	if err := Verify(moved, other, testNow, testKeys(t)); !errors.Is(err, ErrBadSignature) {
		t.Errorf("Verify with the token rewritten: %v, want ErrBadSignature", err)
	}
}

// An answer to one version of a blocker does not answer another version.
func TestVerifyRefusesChangedEvidence(t *testing.T) {
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	changes := map[string]func(*blocker.Blocker){
		"evidence text": func(b *blocker.Blocker) { b.Evidence[0].Text = "tests fail" },
		"evidence time": func(b *blocker.Blocker) { b.Evidence[1].SeenAt = b.Evidence[1].SeenAt.Add(time.Minute) },
		"evidence added": func(b *blocker.Blocker) {
			b.Evidence = append(b.Evidence, blocker.Evidence{SeenAt: testNow, Text: "x"})
		},
		"question": func(b *blocker.Blocker) { b.Question = "Deploy to production?" },
		"options":  func(b *blocker.Blocker) { b.Options = []string{"yes", "no", "later"} },
		"level":    func(b *blocker.Blocker) { b.Level = blocker.LevelD },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			b := testBlocker()
			change(&b)
			if err := Verify(a, b, testNow, testKeys(t)); !errors.Is(err, ErrChangedBlocker) {
				t.Errorf("Verify: %v, want ErrChangedBlocker", err)
			}
			// Rewriting the token's fingerprint to match does not help.
			changed := a
			changed.Fingerprint = FingerprintOf(b)
			if err := Verify(changed, b, testNow, testKeys(t)); !errors.Is(err, ErrBadSignature) {
				t.Errorf("Verify with the token rewritten: %v, want ErrBadSignature", err)
			}
		})
	}
}

func TestVerifyRefusesAnAnswerOutsideItsTime(t *testing.T) {
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	tests := map[string]struct {
		now  time.Time
		want error
	}{
		"at its expiry":            {a.ExpiresAt, ErrExpired},
		"after its expiry":         {a.ExpiresAt.Add(time.Hour), ErrExpired},
		"long before it was given": {testNow.Add(-MaxClockSkew - time.Second), ErrNotYetValid},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if err := Verify(a, testBlocker(), tc.now, testKeys(t)); !errors.Is(err, tc.want) {
				t.Errorf("Verify: %v, want %v", err, tc.want)
			}
		})
	}
}

// Answers the broker should never have signed are refused even with a good
// signature.
func TestVerifyRefusesAnAnswerTheBrokerShouldNotHaveSigned(t *testing.T) {
	s := testSigner(t)
	good := mustSign(t, s, testRequest(), testNow)
	tests := map[string]struct {
		change func(*Answer)
		want   error
	}{
		"answerer below the level": {func(a *Answer) { a.By.MaxLevel = blocker.LevelB }, ErrNotAllowed},
		"answerer with no level":   {func(a *Answer) { a.By.MaxLevel = 0 }, ErrNotAllowed},
		"level not the blocker's":  {func(a *Answer) { a.Level = blocker.LevelB }, ErrNotAllowed},
		"agent with OpenID Connect": {func(a *Answer) {
			a.By.Kind, a.By.MaxLevel = ManagerAgent, blocker.LevelC
		}, ErrInvalid},
		"signed in after answering": {func(a *Answer) { a.SignIn.At = a.AnsweredAt.Add(2 * MaxClockSkew) }, ErrInvalid},
		"option not offered":        {func(a *Answer) { a.Option = "maybe" }, ErrInvalid},
		"neither option nor text":   {func(a *Answer) { a.Option, a.Text = "", "" }, ErrInvalid},
		"expiry before the answer":  {func(a *Answer) { a.ExpiresAt = a.AnsweredAt }, ErrInvalid},
		"expiry too far":            {func(a *Answer) { a.ExpiresAt = a.AnsweredAt.Add(MaxTTL + time.Second) }, ErrInvalid},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			a := good
			tc.change(&a)
			a = resign(s, a)
			if err := Verify(a, testBlocker(), testNow, testKeys(t)); !errors.Is(err, tc.want) {
				t.Errorf("Verify: %v, want %v", err, tc.want)
			}
		})
	}
}
