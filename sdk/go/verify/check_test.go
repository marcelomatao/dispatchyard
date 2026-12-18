package verify

import (
	"errors"
	"testing"
	"time"
)

// verdictOf returns the fixtures' name for what Check returned.
func verdictOf(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return "accept"
	}
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("an error that is not a refusal: %v", err)
	}
	return string(e.Reason)
}

// runCase checks a fixture case as an agent does: trust its keys, then
// check its answer against the blocker's copy at its time.
func runCase(t *testing.T, c fixtureCase) (Verified, error) {
	t.Helper()
	keys, err := keysOf(c.TrustedKeys)
	if err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(time.RFC3339, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	return Check(c.BlockerID, c.Blocker, c.Answer, now, keys)
}

// The SDK gives every case of the shared client fixtures its verdict.
func TestCheckOnTheFixtures(t *testing.T) {
	f := readFixtures(t)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			v, err := runCase(t, c)
			if got := verdictOf(t, err); got != c.Verdict {
				t.Fatalf("got %s (%v), the fixture says %s", got, err, c.Verdict)
			}
			if err == nil && (v.Signature != c.Answer.Signature || v.BlockerID != c.BlockerID ||
				v.Level != c.Blocker.Level || v.Option != c.Answer.Option || v.Text != c.Answer.Text) {
				t.Errorf("the verified answer %+v is not the case's answer", v)
			}
			if err != nil && v != (Verified{}) {
				t.Errorf("a refused answer came back with %+v", v)
			}
		})
	}
}

// A verified answer gives who answered and when, from the signed token.
func TestCheckReturnsTheSignedFields(t *testing.T) {
	c := readFixtures(t).Cases[0]
	v, err := runCase(t, c)
	if err != nil {
		t.Fatal(err)
	}
	want := Verified{
		BlockerID: c.BlockerID, Customer: "acme", Level: "C", Option: "deploy",
		Text: "go ahead, watch the error rate", AnsweredBy: c.Answer.AnsweredBy,
		Answerer:     Answerer{Kind: "person", Issuer: "https://id.example.com", Subject: "user-123", MaxLevel: "D"},
		SignInMethod: "oidc", SignInAt: time.Date(2026, 12, 18, 9, 50, 0, 0, time.UTC),
		AnsweredAt: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
		ExpiresAt:  time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
		KeyID:      readFixtures(t).Keys[0].ID, Signature: c.Answer.Signature,
	}
	if v != want {
		t.Errorf("got  %+v\nwant %+v", v, want)
	}
}

// With no keys, every answer is signed by a key not trusted.
func TestCheckWithNoKeys(t *testing.T) {
	c := readFixtures(t).Cases[0]
	now, err := time.Parse(time.RFC3339, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Check(c.BlockerID, c.Blocker, c.Answer, now, nil); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Check with nil keys: %v, want ErrUnknownKey", err)
	}
}
