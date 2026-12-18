package answer

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// operatorSignedIn is an operator up to top, signed in with OpenID Connect
// at at.
func operatorSignedIn(top role.Level, at time.Time) role.Identity {
	return role.NewIdentity("ana@example.test", top, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: at,
	})
}

// ForPerson gives the person's answerer and sign-in when they may answer
// the level and their sign-in is fresh enough for it.
func TestForPerson(t *testing.T) {
	at := testNow.Add(-5 * time.Minute)
	by, in, err := ForPerson(operatorSignedIn(role.LevelD, at), blocker.LevelD, testNow, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := Answerer{Kind: Person, Name: "ana@example.test", Issuer: "https://id.example.test", Subject: "ana",
		MaxLevel: blocker.LevelD}
	if by != want || in != (SignIn{Method: OIDC, At: at}) {
		t.Errorf("ForPerson = %+v, %+v", by, in)
	}

	owner := role.LocalOwner("uid=1000").WithSignIn(role.SignIn{
		Method: role.SignInLocalSocket, Issuer: "local", Subject: "1000", At: testNow,
	})
	if _, in, err := ForPerson(owner, blocker.LevelD, testNow, 0); err != nil || in.Method != LocalSocket {
		t.Errorf("the local owner: ForPerson = %+v, %v", in, err)
	}
}

// For levels C and D the sign-in must be no older than fresh, ten minutes
// when fresh is zero; levels A and B take any known sign-in time.
func TestForPersonNeedsAFreshSignInForCAndD(t *testing.T) {
	stale := operatorSignedIn(role.LevelD, testNow.Add(-11*time.Minute))
	for _, l := range []blocker.Level{blocker.LevelC, blocker.LevelD} {
		if _, _, err := ForPerson(stale, l, testNow, 0); !errors.Is(err, ErrSignInNeeded) {
			t.Errorf("level %s, sign-in 11 minutes old: err = %v, want ErrSignInNeeded", l, err)
		}
		if _, _, err := ForPerson(stale, l, testNow, time.Hour); err != nil {
			t.Errorf("level %s, sign-in 11 minutes old, an hour allowed: err = %v", l, err)
		}
	}
	for _, l := range []blocker.Level{blocker.LevelA, blocker.LevelB} {
		if _, _, err := ForPerson(stale, l, testNow, 0); err != nil {
			t.Errorf("level %s, sign-in 11 minutes old: err = %v", l, err)
		}
	}
	if DefaultFreshSignIn != 10*time.Minute {
		t.Errorf("DefaultFreshSignIn = %v, want 10m", DefaultFreshSignIn)
	}
}

func TestForPersonRefusals(t *testing.T) {
	noTime := role.NewIdentity("ana@example.test", role.LevelD, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana",
	})
	for _, tc := range []struct {
		name string
		id   role.Identity
		l    blocker.Level
		want error
	}{
		{"an operator up to C, at D", operatorSignedIn(role.LevelC, testNow), blocker.LevelD, ErrNotAllowed},
		{"an admin", role.NewIdentity("root", role.LevelD, role.Admin), blocker.LevelC, ErrNotAllowed},
		{"an admin who is an operator", role.NewIdentity("root", role.LevelD, role.Admin, role.Operator),
			blocker.LevelC, ErrNotAllowed},
		{"a viewer", role.NewIdentity("v", 0, role.Viewer), blocker.LevelA, ErrNotAllowed},
		{"no level", operatorSignedIn(role.LevelD, testNow), 0, ErrNotAllowed},
		{"a sign-in of unknown time, at A", noTime, blocker.LevelA, ErrSignInNeeded},
		{"no sign-in", role.NewIdentity("ana@example.test", role.LevelD, role.Operator), blocker.LevelB,
			ErrSignInNeeded},
		{"a sign-in from the future", operatorSignedIn(role.LevelD, testNow.Add(2*time.Minute)), blocker.LevelD,
			ErrSignInNeeded},
	} {
		if _, _, err := ForPerson(tc.id, tc.l, testNow, 0); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}
