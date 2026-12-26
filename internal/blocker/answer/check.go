package answer

import (
	"slices"
	"time"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// maxBlockerID is the longest blocker id, in bytes, as the schemas allow.
const maxBlockerID = 128

// check checks the answerer's fields and how they signed in; now is the
// checker's clock.
func (a Answerer) check(in SignIn, now time.Time) error {
	switch {
	case a.Kind.String() == "":
		return invalidf("the answerer has no kind")
	case !validText(a.Name, MaxNameLen) || len(a.Name) > MaxNameSize:
		return invalidf("the answerer's name is empty, not UTF-8 or over %d characters or %d bytes", MaxNameLen, MaxNameSize)
	case !validText(a.Issuer, MaxIssuerSize) || len(a.Issuer) > MaxIssuerSize:
		return invalidf("the answerer's issuer is empty, not UTF-8 or over %d bytes", MaxIssuerSize)
	case !validText(a.Subject, MaxSubjectSize) || len(a.Subject) > MaxSubjectSize:
		return invalidf("the answerer's subject is empty, not UTF-8 or over %d bytes", MaxSubjectSize)
	}
	ways := map[Kind][]Method{Person: {OIDC, LocalSocket}, ManagerAgent: {AgentToken},
		Rule: {ConfirmedRule}, Judgment: {CheckedProposal}}
	if !slices.Contains(ways[a.Kind], in.Method) {
		return invalidf("a %s may not sign in by %q", a.Kind, in.Method)
	}
	if in.At.IsZero() || in.At.Sub(now) > MaxClockSkew {
		return invalidf("the sign-in time is not set or in the future")
	}
	return nil
}

// checkChoice checks the option and text of an answer to a blocker offering
// options, which may be none.
func checkChoice(options []string, option, text string) error {
	switch {
	case option == "" && text == "":
		return invalidf("the answer has neither an option nor a text")
	case option != "" && !validText(option, MaxOptionLen):
		return invalidf("the option is not UTF-8 or over %d characters", MaxOptionLen)
	case option != "" && !slices.Contains(options, option):
		return invalidf("the option is not one the blocker offers")
	case text != "" && !validText(text, MaxTextLen):
		return invalidf("the text is not UTF-8 or over %d characters", MaxTextLen)
	}
	return nil
}

// checkBlocker checks the fields of a blocker an answer is bound to.
func checkBlocker(b blocker.Blocker) error {
	switch {
	case b.ID == "" || len(b.ID) > maxBlockerID:
		return invalidf("the blocker id is empty or over %d bytes", maxBlockerID)
	case b.Customer == "" || len(b.Customer) > eventlog.MaxFieldSize:
		return invalidf("the customer is empty or over %d bytes", eventlog.MaxFieldSize)
	case b.Level.String() == "?":
		return invalidf("the blocker has no level")
	}
	return nil
}

// validText reports whether s is UTF-8 of 1 to most characters.
func validText(s string, most int) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && n > 0 && n <= most
}
