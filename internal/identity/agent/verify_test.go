package agent

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const testResource = "https://broker.example.test/mcp"

// signToken signs claims with key as a JWT of the given typ ("" for none).
func signToken(t *testing.T, key jose.JSONWebKey, typ string, claims map[string]any) string {
	t.Helper()
	opts := &jose.SignerOptions{}
	if typ != "" {
		opts = opts.WithType(jose.ContentType(typ))
	}
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.SignatureAlgorithm(key.Algorithm), Key: key}, opts)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(sig).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// unsignedToken builds a compact JWT with the given header and claims and
// the signature sign returns over its signing input.
func unsignedToken(t *testing.T, header, claims map[string]any, sign func(input string) []byte) string {
	t.Helper()
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	input := enc(header) + "." + enc(claims)
	return input + "." + base64.RawURLEncoding.EncodeToString(sign(input))
}

// goodClaims are the claims of a valid token at clock's time.
func goodClaims(now time.Time) map[string]any {
	return map[string]any{
		"iss":       testIssuer,
		"sub":       "build-bot",
		"aud":       testResource,
		"client_id": "build-bot",
		"scope":     ScopeAgent + " other",
		"iat":       now.Add(-time.Minute).Unix(),
		"nbf":       now.Add(-time.Minute).Unix(),
		"exp":       now.Add(5 * time.Minute).Unix(),
	}
}

// hmacToken signs claims with HS256 and secret, as an attacker who knows
// only the server's public key would.
func hmacToken(t *testing.T, secret []byte, claims map[string]any) string {
	t.Helper()
	return unsignedToken(t, map[string]any{"alg": "HS256", "kid": "k1", "typ": "at+jwt"},
		claims, func(in string) []byte {
			m := hmac.New(sha256.New, secret)
			m.Write([]byte(in))
			return m.Sum(nil)
		})
}

func change(c map[string]any, f func(map[string]any)) map[string]any {
	out := make(map[string]any, len(c))
	for k, v := range c {
		out[k] = v
	}
	f(out)
	return out
}

// verifierFixture is a verifier over one authorization server served from
// memory, with key k1 in its key set.
type verifierFixture struct {
	v     *verifier
	k1    jose.JSONWebKey
	clock *fakeClock
	as    *fakeAS
}

func newVerifierFixture(t *testing.T) verifierFixture {
	t.Helper()
	k1 := ecKey(t, "k1")
	as := newFakeAS()
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/jwks"))
	as.set(testIssuer+"/jwks", http.StatusOK, jwksOf(t, k1))
	clock := newClock()
	v := newVerifier(testResource, []string{testIssuer}, newHTTPClient(&http.Client{Transport: as}), clock.Now)
	return verifierFixture{v: v, k1: k1, clock: clock, as: as}
}

func TestVerifyAcceptsAGoodToken(t *testing.T) {
	f := newVerifierFixture(t)
	now := f.clock.Now()
	tests := []struct {
		name   string
		typ    string
		claims map[string]any
	}{
		{"at+jwt", "at+jwt", goodClaims(now)},
		{"application/at+jwt", "application/at+jwt", goodClaims(now)},
		{"typ JWT", "JWT", goodClaims(now)},
		{"no typ", "", goodClaims(now)},
		{"audience in a list", "at+jwt", change(goodClaims(now), func(c map[string]any) {
			c["aud"] = []string{"https://other.example.test", testResource}
		})},
		{"audience with capitals in the host", "at+jwt", change(goodClaims(now), func(c map[string]any) {
			c["aud"] = "HTTPS://Broker.Example.Test/mcp"
		})},
		{"expired within the clock skew", "at+jwt", change(goodClaims(now), func(c map[string]any) {
			c["exp"] = now.Add(-clockSkew / 2).Unix()
		})},
		{"not before within the clock skew", "at+jwt", change(goodClaims(now), func(c map[string]any) {
			c["nbf"] = now.Add(clockSkew / 2).Unix()
		})},
		{"no nbf or iat", "at+jwt", change(goodClaims(now), func(c map[string]any) {
			delete(c, "nbf")
			delete(c, "iat")
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.v.verify(t.Context(), signToken(t, f.k1, tc.typ, tc.claims))
			if err != nil {
				t.Fatalf("verify() error = %v", err)
			}
			if got.issuer != testIssuer || got.clientID != "build-bot" || got.subject != "build-bot" {
				t.Errorf("verify() = %+v", got)
			}
			if !slices.Equal(got.scopes, []string{ScopeAgent, "other"}) {
				t.Errorf("scopes = %q", got.scopes)
			}
		})
	}
}

func TestVerifyRefuses(t *testing.T) {
	f := newVerifierFixture(t)
	now := f.clock.Now()
	other := ecKey(t, "k1") // same key id, another key
	unknown := ecKey(t, "k9")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		token   func(t *testing.T) string
		wantErr error
	}{
		{"empty", func(*testing.T) string { return "" }, errMalformed},
		{"not a JWT", func(*testing.T) string { return "abc.def" }, errMalformed},
		{"oversize", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["pad"] = strings.Repeat("a", maxTokenBytes)
			}))
		}, errMalformed},
		{"expired", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["exp"] = now.Add(-clockSkew - time.Second).Unix()
			}))
		}, errExpired},
		{"no expiry", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) { delete(c, "exp") }))
		}, errExpired},
		{"not yet valid", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["nbf"] = now.Add(clockSkew + time.Second).Unix()
			}))
		}, errExpired},
		{"issued in the future", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["iat"] = now.Add(clockSkew + time.Second).Unix()
			}))
		}, errExpired},
		{"wrong audience", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["aud"] = "https://broker.example.test/other"
			}))
		}, errWrongAudience},
		{"audience with a trailing slash", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["aud"] = testResource + "/"
			}))
		}, errWrongAudience},
		{"audience is the client id", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) { c["aud"] = "build-bot" }))
		}, errWrongAudience},
		{"no audience", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) { delete(c, "aud") }))
		}, errWrongAudience},
		{"wrong issuer", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["iss"] = "https://evil.example.test"
			}))
		}, errUnknownIssuer},
		{"issuer with a trailing slash", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				c["iss"] = testIssuer + "/"
			}))
		}, errUnknownIssuer},
		{"unknown key id", func(t *testing.T) string {
			return signToken(t, unknown, "at+jwt", goodClaims(now))
		}, errUnknownKey},
		{"another key with the same key id", func(t *testing.T) string {
			return signToken(t, other, "at+jwt", goodClaims(now))
		}, errBadSignature},
		{"no key id", func(t *testing.T) string {
			k := f.k1
			k.KeyID = ""
			return signToken(t, k, "at+jwt", goodClaims(now))
		}, errMalformed},
		{"alg none", func(t *testing.T) string {
			return unsignedToken(t, map[string]any{"alg": "none", "kid": "k1", "typ": "at+jwt"},
				goodClaims(now), func(string) []byte { return nil })
		}, errMalformed},
		{"HMAC keyed with the public key's DER", func(t *testing.T) string {
			pub := f.k1.Public()
			der, err := x509.MarshalPKIXPublicKey(pub.Key)
			if err != nil {
				t.Fatal(err)
			}
			return hmacToken(t, der, goodClaims(now))
		}, errMalformed},
		{"HMAC keyed with the public key's JWK", func(t *testing.T) string {
			jwk, err := json.Marshal(f.k1.Public())
			if err != nil {
				t.Fatal(err)
			}
			return hmacToken(t, jwk, goodClaims(now))
		}, errMalformed},
		{"key of another type than its alg", func(t *testing.T) string {
			k := jose.JSONWebKey{Key: rsaKey, KeyID: "k1", Algorithm: string(jose.RS256)}
			return signToken(t, k, "at+jwt", goodClaims(now))
		}, errBadSignature},
		{"an ID token typ", func(t *testing.T) string {
			return signToken(t, f.k1, "id_token+jwt", goodClaims(now))
		}, errMalformed},
		{"a DPoP proof typ", func(t *testing.T) string {
			return signToken(t, f.k1, "dpop+jwt", goodClaims(now))
		}, errMalformed},
		{"two client ids", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) { c["azp"] = "someone-else" }))
		}, errNoClient},
		{"no client", func(t *testing.T) string {
			return signToken(t, f.k1, "at+jwt", change(goodClaims(now), func(c map[string]any) {
				delete(c, "client_id")
				delete(c, "sub")
			}))
		}, errNoClient},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.v.verify(t.Context(), tc.token(t))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("verify() = %+v, %v; want %v", got, err, tc.wantErr)
			}
		})
	}
}

func TestVerifyErrorsDoNotHoldTheToken(t *testing.T) {
	f := newVerifierFixture(t)
	raw := signToken(t, f.k1, "at+jwt", change(goodClaims(f.clock.Now()), func(c map[string]any) {
		c["aud"] = "https://other.example.test"
	}))
	_, err := f.v.verify(t.Context(), raw)
	if err == nil {
		t.Fatal("verify() error = nil")
	}
	for _, part := range strings.Split(raw, ".") {
		if strings.Contains(err.Error(), part) {
			t.Errorf("error holds part of the token: %v", err)
		}
	}
}
