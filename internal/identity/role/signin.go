package role

import (
	"fmt"
	"time"
)

// MaxClockSkew is how far ahead of the checker's clock a sign-in's time
// may be and still count as fresh.
const MaxClockSkew = time.Minute

// SignInMethod is how a person proved who they are.
type SignInMethod int

// The sign-in methods.
const (
	// SignInOIDC is OpenID Connect: At is the provider's auth_time.
	SignInOIDC SignInMethod = iota + 1
	// SignInLocalSocket is the owner of a local broker's socket: At is when
	// the connection was checked.
	SignInLocalSocket
)

var signInNames = [...]string{SignInOIDC: "oidc", SignInLocalSocket: "local-socket"}

func (m SignInMethod) valid() bool { return m >= SignInOIDC && m <= SignInLocalSocket }

// String returns the method's name.
func (m SignInMethod) String() string {
	if !m.valid() {
		return fmt.Sprintf("SignInMethod(%d)", int(m))
	}
	return signInNames[m]
}

// SignIn is how and when the person behind an Identity signed in, and who
// they are to whatever checked it: an OpenID Connect issuer and subject, or
// "local" and the socket owner's user id.
type SignIn struct {
	Method          SignInMethod
	Issuer, Subject string
	// At is when they last proved who they are; zero when it is not known.
	At time.Time
	// Expires is when what they are signed in by ends: their session or
	// their token. Zero means it does not end by itself.
	Expires time.Time
}

// WithSignIn returns id with its sign-in set to s. A sign-in grants
// nothing: the roles alone decide what id may do. One by a method that is
// not one is dropped.
func (id Identity) WithSignIn(s SignIn) Identity {
	if !s.Method.valid() {
		s = SignIn{}
	}
	id.signIn = s
	return id
}

// SignIn returns how the identity signed in, and whether that is known.
func (id Identity) SignIn() (SignIn, bool) { return id.signIn, id.signIn.Method.valid() }

// FreshFor reports whether id's sign-in is recent enough at now to answer a
// blocker of level l: any sign-in for levels A and B, and for levels C and
// D one whose time is known and no older than maxAge, nor more than
// MaxClockSkew ahead of now. Whether id may answer l at all is MayAnswer's
// decision.
func FreshFor(id Identity, l Level, now time.Time, maxAge time.Duration) bool {
	switch {
	case !l.Valid():
		return false
	case l < LevelC:
		return true
	}
	at := id.signIn.At
	if !id.signIn.Method.valid() || at.IsZero() {
		return false
	}
	return now.Sub(at) <= maxAge && at.Sub(now) <= MaxClockSkew
}
