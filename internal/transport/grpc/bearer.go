package grpctransport

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/metadata"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// maxTokenBytes bounds a bearer token, so a huge one is refused before it
// is parsed. ID tokens are a few kilobytes at most.
const maxTokenBytes = 16 << 10

var errNoTokens = errors.New("bearer: no ID token verifier")

// IDTokens verifies people's ID tokens; *oidc.Auth is one.
type IDTokens interface {
	VerifyIDToken(ctx context.Context, raw string) (oidc.Session, error)
}

var _ IDTokens = (*oidc.Auth)(nil)

// Bearer identifies the callers of a cluster-mode broker by the ID token
// that its people's OpenID Connect provider gave them, sent as the one
// "authorization" value "Bearer <token>": the JSON gateway fills it from
// the Authorization header. Tokens checks the token, and Roles gives the
// person their roles from its groups. The identity carries the person's
// sign-in: OpenID Connect, by the token's issuer and subject, at its
// auth_time, unknown when the token has none, until its exp. A call with no such value, or
// one Tokens refuses, carries no identity and is refused.
type Bearer struct {
	Tokens IDTokens
	Roles  role.Mapping
}

var _ Authenticator = Bearer{}

// Authenticate returns ctx with the person's identity, or an error when the
// call carries no valid ID token.
func (b Bearer) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	if b.Tokens == nil {
		return nil, errNoTokens
	}
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) != 1 {
		return nil, errors.New("bearer: no authorization, or more than one")
	}
	scheme, token, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > maxTokenBytes {
		return nil, errors.New("bearer: the authorization is not a bearer token")
	}
	s, err := b.Tokens.VerifyIDToken(ctx, token)
	if err != nil {
		return nil, err
	}
	id := b.Roles.Identity(s.DisplayName(), s.Groups).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: s.Issuer, Subject: s.Subject, At: s.AuthTime, Expires: s.ExpiresAt,
	})
	return role.NewContext(ctx, id), nil
}
