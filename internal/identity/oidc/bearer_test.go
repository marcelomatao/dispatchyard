package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// bearerClaims are the claims of a good ID token for the broker, issued
// now by p, for a person who signed in five minutes ago.
func bearerClaims(p *fakeProvider, now time.Time) map[string]any {
	return map[string]any{
		"iss": p.issuer(), "sub": "person-1", "aud": testClientID,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"auth_time": now.Add(-5 * time.Minute).Unix(),
		"email":     "ada@example.test", "email_verified": true, "groups": []string{"operators"},
	}
}

func TestVerifyIDTokenNamesThePerson(t *testing.T) {
	ta := newTestAuth(t)
	now := ta.clock.Now()
	s, err := ta.auth.VerifyIDToken(t.Context(), ta.provider.sign(bearerClaims(ta.provider, now)))
	if err != nil {
		t.Fatal(err)
	}
	if s.Subject != "person-1" || s.Issuer != ta.provider.issuer() || s.Email != "ada@example.test" ||
		!s.EmailVerified || !slices.Equal(s.Groups, []string{"operators"}) {
		t.Errorf("VerifyIDToken = %+v", s)
	}
	if want := now.Add(-5 * time.Minute).Truncate(time.Second); !s.AuthTime.Equal(want) {
		t.Errorf("AuthTime = %v, want %v", s.AuthTime, want)
	}
	if want := now.Add(time.Hour).Truncate(time.Second); !s.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %v, want the token's exp, %v", s.ExpiresAt, want)
	}
	if s.DisplayName() != "ada@example.test" {
		t.Errorf("DisplayName() = %q, want the verified email", s.DisplayName())
	}
	s.EmailVerified = false
	if s.DisplayName() != "person-1" {
		t.Errorf("DisplayName() of an unverified email = %q, want the subject", s.DisplayName())
	}
}

// A token with no auth_time says nothing of when the person signed in:
// AuthTime stays zero, so no fresh sign-in can be taken from it.
func TestVerifyIDTokenWithoutAuthTime(t *testing.T) {
	ta := newTestAuth(t)
	c := bearerClaims(ta.provider, ta.clock.Now())
	delete(c, "auth_time")
	s, err := ta.auth.VerifyIDToken(t.Context(), ta.provider.sign(c))
	if err != nil {
		t.Fatal(err)
	}
	if !s.AuthTime.IsZero() {
		t.Errorf("AuthTime = %v, want zero", s.AuthTime)
	}
}

func TestVerifyIDTokenRefuses(t *testing.T) {
	ta := newTestAuth(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := ta.clock.Now()
	tests := []struct {
		name   string
		change func(c map[string]any)
		key    *rsa.PrivateKey
		raw    string
	}{
		{name: "an expired token", change: func(c map[string]any) {
			c["iat"], c["exp"] = now.Add(-2*time.Hour).Unix(), now.Add(-time.Hour).Unix()
		}},
		{name: "another audience", change: func(c map[string]any) { c["aud"] = "another-client" }},
		{name: "several audiences, not authorized for the broker", change: func(c map[string]any) {
			c["aud"] = []string{testClientID, "another-client"}
		}},
		{name: "another issuer", change: func(c map[string]any) { c["iss"] = "https://other.example.test" }},
		{name: "no subject", change: func(c map[string]any) { delete(c, "sub") }},
		{name: "signed with another key", key: other},
		{name: "not a token", raw: "not-a-jwt"},
		{name: "empty", raw: " "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			if raw == "" {
				c := bearerClaims(ta.provider, now)
				if tc.change != nil {
					tc.change(c)
				}
				ta.provider.signKey = tc.key
				raw = ta.provider.sign(c)
				ta.provider.signKey = nil
			}
			_, err := ta.auth.VerifyIDToken(t.Context(), strings.TrimSpace(raw))
			if !errors.Is(err, ErrToken) {
				t.Errorf("VerifyIDToken = %v, want ErrToken", err)
			}
		})
	}
	c := bearerClaims(ta.provider, now)
	c["aud"], c["azp"] = []string{testClientID, "another-client"}, testClientID
	if _, err := ta.auth.VerifyIDToken(t.Context(), ta.provider.sign(c)); err != nil {
		t.Errorf("a token for several audiences, authorized for the broker: %v", err)
	}
}
