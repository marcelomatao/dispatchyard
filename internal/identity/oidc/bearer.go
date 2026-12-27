package oidc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrToken is returned for an ID token VerifyIDToken refuses.
var ErrToken = errors.New("oidc: the ID token is not valid for the broker")

// VerifyIDToken checks an ID token that a client, such as the command
// line, sends as a bearer token in place of a session cookie: signed with
// one of the provider's published keys, issued by the provider, for the
// broker's client id (and, when it has several audiences, authorized for
// it in azp), not expired at the Auth's clock, and naming a subject. It
// returns the person it names as a Session with only the identity fields
// and ExpiresAt, the token's exp, set. AuthTime is the token's auth_time,
// but no later than its iat, and zero when it has none: nothing then says
// when the person signed in. The nonce is not checked, since no sign-in of
// the broker's asked for the token. Every refusal wraps ErrToken, and none
// holds the token.
func (a *Auth) VerifyIDToken(ctx context.Context, raw string) (Session, error) {
	idt, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		// go-oidc's errors name the check that failed, never the token.
		return Session{}, fmt.Errorf("%w: %w", ErrToken, err)
	}
	var cl claims
	switch {
	case idt.Subject == "":
		return Session{}, fmt.Errorf("%w: it names no subject", ErrToken)
	case idt.Claims(&cl) != nil:
		return Session{}, fmt.Errorf("%w: its claims do not parse", ErrToken)
	case len(idt.Audience) > 1 && cl.AuthorizedBy != a.oauth.ClientID:
		return Session{}, fmt.Errorf("%w: it is for several audiences and not authorized for the broker", ErrToken)
	}
	s := Session{
		Subject: idt.Subject, Issuer: idt.Issuer, Email: cl.Email,
		EmailVerified: isTrue(cl.EmailVerified), Groups: slices.Clone(cl.Groups),
		ExpiresAt: idt.Expiry.UTC(),
	}
	if cl.AuthTime > 0 {
		s.AuthTime = earlier(time.Unix(int64(cl.AuthTime), 0), idt.IssuedAt).UTC()
	}
	return s, nil
}

// DisplayName is how the person is shown: their verified email, or else
// their subject.
func (s Session) DisplayName() string {
	if s.EmailVerified && s.Email != "" {
		return s.Email
	}
	return s.Subject
}
