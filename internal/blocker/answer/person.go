package answer

import (
	"cmp"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// DefaultFreshSignIn is how recent a person's sign-in must be to answer a
// blocker of level C or D, unless the broker is set otherwise.
const DefaultFreshSignIn = 10 * time.Minute

// ErrSignInNeeded is returned by ForPerson when the person must sign in
// again before they answer: their sign-in time is not known, or, for
// levels C and D, it is too old.
var ErrSignInNeeded = errors.New("answer: sign in again to answer")

// signInMethods are the ways a person signs in, as an answer records them.
var signInMethods = map[role.SignInMethod]Method{
	role.SignInOIDC:        OIDC,
	role.SignInLocalSocket: LocalSocket,
}

// ForPerson checks that the person id may answer a blocker of level l at
// now, and returns the answerer and sign-in their answer records. It is
// the one check every way a person answers goes through, the admin API's
// and the board's alike. It returns ErrNotAllowed unless role.MayAnswer
// lets id answer l, and an error wrapping ErrSignInNeeded unless the time
// of id's sign-in is known and, for levels C and D, no older than fresh
// (role.FreshFor); a fresh of zero means DefaultFreshSignIn.
func ForPerson(id role.Identity, l blocker.Level, now time.Time, fresh time.Duration) (Answerer, SignIn, error) {
	if !role.MayAnswer(id, roleLevel(l)) {
		return Answerer{}, SignIn{}, fmt.Errorf("%w: level %s", ErrNotAllowed, l)
	}
	in, ok := id.SignIn()
	if !ok || in.At.IsZero() || signInMethods[in.Method] == 0 {
		return Answerer{}, SignIn{}, fmt.Errorf("%w: the time you signed in is not known", ErrSignInNeeded)
	}
	fresh = cmp.Or(fresh, DefaultFreshSignIn)
	if !role.FreshFor(id, roleLevel(l), now, fresh) {
		return Answerer{}, SignIn{}, fmt.Errorf("%w: answering a blocker of level %s needs a sign-in within the last %v",
			ErrSignInNeeded, l, fresh)
	}
	return PersonAnswerer(id, in.Issuer, in.Subject), SignIn{Method: signInMethods[in.Method], At: in.At}, nil
}
