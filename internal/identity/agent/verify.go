package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// maxTokenBytes bounds an access token, checked before it is parsed.
	maxTokenBytes = 16 << 10
	// clockSkew is how far the broker's clock may differ from an
	// authorization server's when exp, nbf and iat are checked.
	clockSkew = 30 * time.Second
)

// allowedAlgs are the signature algorithms an access token may use: only
// asymmetric ones, so "none" and HMAC (a public key used as an HMAC
// secret) are refused before any key is looked at.
var allowedAlgs = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.EdDSA,
}

// Why a token is refused. None of them holds any part of the token.
var (
	errMalformed     = errors.New("agent: token is not a signed JWT the broker accepts")
	errUnknownIssuer = errors.New("agent: token is from an issuer the broker does not trust")
	errBadSignature  = errors.New("agent: token signature does not verify")
	errExpired       = errors.New("agent: token is expired or not yet valid")
	errWrongAudience = errors.New("agent: token was not issued for this broker")
	errNoClient      = errors.New("agent: token does not say which client it was issued to")
)

// verifier checks access tokens as an OAuth 2.1 resource server must
// (OAuth 2.1 section 5.2, RFC 8707, RFC 9068): signed by a key of an
// authorization server it trusts, issued by that server, for the broker's
// own resource, and current.
type verifier struct {
	resource string
	issuers  map[string]*issuerKeys
	now      func() time.Time
}

// verified is what a checked token says. It holds no part of the token.
type verified struct {
	issuer   string
	subject  string
	clientID string
	scopes   []string
	expiry   time.Time
	issuedAt time.Time // zero without iat
}

// newVerifier returns a verifier for tokens issued for resource by the
// authorization servers issuers, fetching their keys with client.
func newVerifier(resource string, issuers []string, client *http.Client, now func() time.Time) *verifier {
	v := &verifier{resource: resource, issuers: make(map[string]*issuerKeys, len(issuers)), now: now}
	for _, iss := range issuers {
		v.issuers[iss] = newIssuerKeys(iss, client, now)
	}
	return v
}

// verify checks raw and returns what it says, or an error that wraps one of
// the err values above.
func (v *verifier) verify(ctx context.Context, raw string) (verified, error) {
	if raw == "" || len(raw) > maxTokenBytes {
		return verified{}, errMalformed
	}
	tok, err := jwt.ParseSigned(raw, allowedAlgs)
	if err != nil || len(tok.Headers) != 1 {
		return verified{}, errMalformed
	}
	h := tok.Headers[0]
	if h.KeyID == "" || !acceptedType(h) {
		return verified{}, errMalformed
	}
	// The issuer is read before the signature is checked only to pick the
	// keys to check it with; it is compared again below, signed.
	var unsafe jwt.Claims
	if err := tok.UnsafeClaimsWithoutVerification(&unsafe); err != nil {
		return verified{}, errMalformed
	}
	keys, ok := v.issuers[unsafe.Issuer]
	if !ok {
		return verified{}, errUnknownIssuer
	}
	key, err := keys.key(ctx, h.KeyID)
	if err != nil {
		return verified{}, fmt.Errorf("%w: %w", errBadSignature, err)
	}
	if key.Algorithm != "" && key.Algorithm != h.Algorithm {
		return verified{}, errBadSignature
	}
	var c tokenClaims
	if err := tok.Claims(key.Key, &c); err != nil {
		return verified{}, errBadSignature
	}
	return v.check(c, keys.issuer)
}

// check checks the signed claims c of a token from issuer.
func (v *verifier) check(c tokenClaims, issuer string) (verified, error) {
	if c.Issuer != issuer {
		return verified{}, errUnknownIssuer
	}
	if c.Expiry == nil {
		return verified{}, errExpired
	}
	if err := c.ValidateWithLeeway(jwt.Expected{Time: v.now()}, clockSkew); err != nil {
		return verified{}, errExpired
	}
	if !v.forThisResource(c.Audience) {
		return verified{}, errWrongAudience
	}
	client, err := clientOf(c)
	if err != nil {
		return verified{}, err
	}
	scopes, err := scopesOf(c)
	if err != nil {
		return verified{}, errMalformed
	}
	var issuedAt time.Time
	if c.IssuedAt != nil {
		issuedAt = c.IssuedAt.Time()
	}
	return verified{
		issuedAt: issuedAt,
		issuer:   issuer,
		subject:  c.Subject,
		clientID: client,
		scopes:   scopes,
		expiry:   c.Expiry.Time(),
	}, nil
}

// forThisResource reports whether the audience names the broker's resource
// (RFC 8707 section 2). The scheme and host compare without regard to case,
// as the MCP authorization spec asks; the path compares exactly.
func (v *verifier) forThisResource(aud jwt.Audience) bool {
	for _, a := range aud {
		if a == v.resource {
			return true
		}
		u, err := url.Parse(a)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			continue
		}
		if canonical(u) == v.resource {
			return true
		}
	}
	return false
}

// acceptedType reports whether the token's typ header, if any, is one an
// access token carries: "at+jwt" (RFC 9068) or the plain "JWT" many
// authorization servers still send. Any other type, such as an ID token's
// or a DPoP proof's, is refused.
func acceptedType(h jose.Header) bool {
	typ, ok := h.ExtraHeaders[jose.HeaderType]
	if !ok {
		return true
	}
	s, ok := typ.(string)
	if !ok {
		return false
	}
	switch strings.ToLower(s) {
	case "at+jwt", "application/at+jwt", "jwt":
		return true
	}
	return false
}
