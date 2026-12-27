package grpctransport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// fakeTokens takes the token "good" for ana, an operator up to D who
// signed in at signedIn, and refuses every other.
type fakeTokens struct{ signedIn time.Time }

func (f fakeTokens) VerifyIDToken(_ context.Context, raw string) (oidc.Session, error) {
	if raw != "good" {
		return oidc.Session{}, oidc.ErrToken
	}
	return oidc.Session{
		Subject: "u-ana", Issuer: "https://idp.example.test", Email: "ana@example.test",
		EmailVerified: true, Groups: []string{"ops", "unmapped"}, AuthTime: f.signedIn,
		ExpiresAt: f.signedIn.Add(time.Hour),
	}, nil
}

func TestBearer(t *testing.T) {
	signedIn := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	roles, err := role.NewMapping([]role.Grant{{Group: "ops", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelD}})
	if err != nil {
		t.Fatal(err)
	}
	auth := Bearer{Tokens: fakeTokens{signedIn: signedIn}, Roles: roles}
	tests := []struct {
		name   string
		values []string // the authorization metadata; nil sends none
		ok     bool
	}{
		{name: "a good token", values: []string{"Bearer good"}, ok: true},
		{name: "the scheme in lower case", values: []string{"bearer good"}, ok: true},
		{name: "no authorization"},
		{name: "a bad token", values: []string{"Bearer bad"}},
		{name: "another scheme", values: []string{"Basic good"}},
		{name: "no token", values: []string{"Bearer "}},
		{name: "two values", values: []string{"Bearer good", "Bearer good"}},
		{name: "a token too long", values: []string{"Bearer " + strings.Repeat("g", maxTokenBytes+1)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.values != nil {
				md := metadata.MD{"authorization": tc.values}
				ctx = metadata.NewIncomingContext(ctx, md)
			}
			got, err := auth.Authenticate(ctx, "/x/Y")
			if !tc.ok {
				if err == nil {
					t.Fatal("Authenticate() = nil error, want a refusal")
				}
				return
			}
			if err != nil {
				t.Fatalf("Authenticate() error = %v", err)
			}
			id, ok := role.FromContext(got)
			if !ok {
				t.Fatal("the context holds no identity")
			}
			if id.Name != "ana@example.test" || !role.MayAnswer(id, role.LevelD) || id.Has(role.Admin) {
				t.Errorf("identity = %q with roles %v up to %v", id.Name, id.Roles(), id.MaxLevel())
			}
			in, _ := id.SignIn()
			want := role.SignIn{Method: role.SignInOIDC, Issuer: "https://idp.example.test", Subject: "u-ana", At: signedIn, Expires: signedIn.Add(time.Hour)}
			if in != want {
				t.Errorf("SignIn() = %+v, want %+v", in, want)
			}
		})
	}
}

func TestBearerNeedsTokens(t *testing.T) {
	ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": {"Bearer good"}})
	if _, err := (Bearer{}).Authenticate(ctx, "/x/Y"); !errors.Is(err, errNoTokens) {
		t.Errorf("Authenticate() with no verifier = %v, want errNoTokens", err)
	}
}
