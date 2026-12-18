package verify

// Reason says why an answer, or a broker's copy of a blocker, was refused.
// The names are the verdicts of the shared client fixtures.
type Reason string

// The reasons, in the order Check looks for them.
const (
	Malformed      Reason = "malformed"       // not in the exact form SPEC.md describes
	UnknownKey     Reason = "unknown_key"     // signed by a key the agent does not trust
	OtherBlocker   Reason = "other_blocker"   // the answer is to another blocker or customer
	ChangedBlocker Reason = "changed_blocker" // the blocker is not the content that was answered or raised
	BadSignature   Reason = "bad_signature"   // the signature does not verify
	NotAllowed     Reason = "not_allowed"     // the answerer may not answer the blocker's level
	Invalid        Reason = "invalid"         // the answer breaks a rule the broker signs by
	NotYetValid    Reason = "not_yet_valid"   // given more than a minute after the agent's clock
	Expired        Reason = "expired"         // the agent's clock is at or after the expiry
)

// Error is a refusal. Match it with errors.Is against the Err values, or
// read its Reason with errors.As. Its message names fields, never their
// text.
type Error struct {
	Reason Reason
	Detail string
}

// The refusals, for errors.Is.
var (
	ErrMalformed      = &Error{Reason: Malformed}
	ErrUnknownKey     = &Error{Reason: UnknownKey}
	ErrOtherBlocker   = &Error{Reason: OtherBlocker}
	ErrChangedBlocker = &Error{Reason: ChangedBlocker}
	ErrBadSignature   = &Error{Reason: BadSignature}
	ErrNotAllowed     = &Error{Reason: NotAllowed}
	ErrInvalid        = &Error{Reason: Invalid}
	ErrNotYetValid    = &Error{Reason: NotYetValid}
	ErrExpired        = &Error{Reason: Expired}
)

func (e *Error) Error() string {
	if e.Detail == "" {
		return "dispatchyard: answer refused: " + string(e.Reason)
	}
	return "dispatchyard: answer refused: " + string(e.Reason) + ": " + e.Detail
}

// Is reports whether target is the Err value of e's reason.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error) //nolint:errorlint // Is compares one level; errors.Is unwraps
	return ok && t.Detail == "" && t.Reason == e.Reason
}

func refuse(r Reason, detail string) error { return &Error{Reason: r, Detail: detail} }
