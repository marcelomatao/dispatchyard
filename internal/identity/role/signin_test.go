package role

import (
	"testing"
	"time"
)

func TestIdentityCarriesItsSignIn(t *testing.T) {
	id := NewIdentity("ana", LevelD, Operator)
	if _, ok := id.SignIn(); ok {
		t.Error("a new identity has a sign-in")
	}
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	in := SignIn{Method: SignInOIDC, Issuer: "https://idp.example.test", Subject: "u1", At: at, Expires: at.Add(time.Hour)}
	got, ok := id.WithSignIn(in).SignIn()
	if !ok || got != in {
		t.Errorf("SignIn() = %+v, %v, want %+v", got, ok, in)
	}
	if _, ok := id.WithSignIn(SignIn{Method: SignInMethod(9), Issuer: "x", Subject: "y"}).SignIn(); ok {
		t.Error("a sign-in by an unknown method was kept")
	}
	if !Allows(id.WithSignIn(in), Answer) {
		t.Error("a sign-in changed what the identity may do")
	}
}

func TestSignInMethodNames(t *testing.T) {
	for m, want := range map[SignInMethod]string{
		SignInOIDC: "oidc", SignInLocalSocket: "local-socket", SignInMethod(0): "SignInMethod(0)",
	} {
		if got := m.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(m), got, want)
		}
	}
}

// TestFreshFor is the table of who may answer which level as their sign-in
// ages: levels A and B take any sign-in, levels C and D one within maxAge
// whose time is known.
func TestFreshFor(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const maxAge = 10 * time.Minute
	signedIn := func(at time.Time) Identity {
		return NewIdentity("ana", LevelD, Operator).WithSignIn(SignIn{
			Method: SignInOIDC, Issuer: "https://idp.example.test", Subject: "u1", At: at,
		})
	}
	tests := []struct {
		name  string
		id    Identity
		level Level
		want  bool
	}{
		{"A, signed in long ago", signedIn(now.Add(-48 * time.Hour)), LevelA, true},
		{"B, sign-in time unknown", signedIn(time.Time{}), LevelB, true},
		{"B, no sign-in at all", NewIdentity("ana", LevelD, Operator), LevelB, true},
		{"C, just now", signedIn(now), LevelC, true},
		{"C, at the bound", signedIn(now.Add(-maxAge)), LevelC, true},
		{"C, a second past the bound", signedIn(now.Add(-maxAge - time.Second)), LevelC, false},
		{"D, a minute ahead of the clock", signedIn(now.Add(time.Minute)), LevelD, true},
		{"D, further ahead of the clock", signedIn(now.Add(2 * time.Minute)), LevelD, false},
		{"D, sign-in time unknown", signedIn(time.Time{}), LevelD, false},
		{"D, no sign-in at all", NewIdentity("ana", LevelD, Operator), LevelD, false},
		{"no level", signedIn(now), Level(0), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FreshFor(tc.id, tc.level, now, maxAge); got != tc.want {
				t.Errorf("FreshFor = %v, want %v", got, tc.want)
			}
		})
	}
}
