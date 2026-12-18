package verify

import (
	"errors"
	"fmt"
	"testing"
)

// A refusal matches its own Err value, wrapped or not, and no other, and
// its reason reads back with errors.As.
func TestRefusalsMatchTheirReason(t *testing.T) {
	all := []*Error{ErrMalformed, ErrUnknownKey, ErrOtherBlocker, ErrChangedBlocker, ErrBadSignature,
		ErrNotAllowed, ErrInvalid, ErrNotYetValid, ErrExpired}
	for _, want := range all {
		err := fmt.Errorf("wait: %w", refuse(want.Reason, "a field"))
		for _, other := range all {
			if got := errors.Is(err, other); got != (other == want) {
				t.Errorf("errors.Is(%v, %v) = %t", err, other, got)
			}
		}
		var e *Error
		if !errors.As(err, &e) || e.Reason != want.Reason || e.Detail != "a field" {
			t.Errorf("errors.As(%v) = %+v", err, e)
		}
	}
	if got := refuse(Expired, "at noon").Error(); got != "dispatchyard: answer refused: expired: at noon" {
		t.Errorf("Error() = %q", got)
	}
	if got := ErrExpired.Error(); got != "dispatchyard: answer refused: expired" {
		t.Errorf("Error() = %q", got)
	}
}
