package answer

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrMalformed is returned for a wire answer that is not in the form this
// package writes. Its message names the field, never its text.
var ErrMalformed = errors.New("answer: malformed")

// MaxTokenLen is the longest signature token, the schema's limit.
const MaxTokenLen = 4096

// tokenPrefix starts every signature token and names its version.
const tokenPrefix = "dya1."

// Wire is an answer as version 1 of the wait_for_answer tool's output sends
// it. Its Signature is a token holding the signature and the signed fields
// the schema has no place for; see SPEC.md.
type Wire struct {
	Option     string `json:"option,omitempty"`
	Text       string `json:"text,omitempty"`
	Level      string `json:"level"`
	AnsweredBy string `json:"answered_by"`
	AnsweredAt string `json:"answered_at"`
	ExpiresAt  string `json:"expires_at"`
	Signature  string `json:"signature"`
}

// Wire returns a in its wire form.
func (a Answer) Wire() Wire {
	out := tokenFields(a)
	return Wire{
		Option: a.Option, Text: a.Text, Level: a.Level.String(), AnsweredBy: a.By.Name,
		AnsweredAt: formatTime(a.AnsweredAt), ExpiresAt: formatTime(a.ExpiresAt),
		Signature: tokenPrefix + base64.RawURLEncoding.EncodeToString(out),
	}
}

// ParseWire reads an answer from its wire form. It checks the form only, and
// returns an error matching ErrMalformed for anything this package would not
// have written; whether the answer may be acted on is Verify's decision.
func ParseWire(w Wire) (Answer, error) {
	level, err := blocker.ParseLevel(w.Level)
	if err != nil {
		return Answer{}, malformedf("level")
	}
	a := Answer{Level: level, Option: w.Option, Text: w.Text, By: Answerer{Name: w.AnsweredBy}}
	switch {
	case w.Option == "" && w.Text == "",
		w.Option != "" && !validText(w.Option, MaxOptionLen),
		w.Text != "" && !validText(w.Text, MaxTextLen):
		return Answer{}, malformedf("option or text")
	case !validText(w.AnsweredBy, MaxNameLen) || len(w.AnsweredBy) > MaxNameSize:
		return Answer{}, malformedf("answered_by")
	}
	if a.AnsweredAt, err = parseTime(w.AnsweredAt); err != nil {
		return Answer{}, malformedf("answered_at")
	}
	if a.ExpiresAt, err = parseTime(w.ExpiresAt); err != nil {
		return Answer{}, malformedf("expires_at")
	}
	if err := parseToken(w.Signature, &a); err != nil {
		return Answer{}, err
	}
	return a, nil
}

// tokenFields is the token's payload; see SPEC.md.
func tokenFields(a Answer) []byte {
	var out []byte
	for _, s := range []string{
		a.KeyID, a.BlockerID, string(a.Customer), string(a.Fingerprint[:]), a.By.Kind.String(),
		a.By.Issuer, a.By.Subject, a.By.MaxLevel.String(), a.SignIn.Method.String(),
		formatTime(a.SignIn.At), string(a.Signature),
	} {
		out = appendStr(out, s)
	}
	return out
}

// parseToken reads a signature token into a.
func parseToken(token string, a *Answer) error {
	b64, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok || len(token) > MaxTokenLen {
		return malformedf("signature is not a %s token of at most %d characters", tokenPrefix, MaxTokenLen)
	}
	payload, err := decodeBase64URL(b64)
	if err != nil {
		return malformedf("signature is not unpadded base64url")
	}
	var f [11]string
	for i := range f {
		if f[i], payload, ok = cutStr(payload); !ok {
			return malformedf("signature token is truncated")
		}
	}
	if len(payload) != 0 {
		return malformedf("signature token has %d bytes after its fields", len(payload))
	}
	a.KeyID, a.BlockerID, a.Customer = f[0], f[1], eventlog.CustomerID(f[2])
	a.By.Issuer, a.By.Subject, a.Signature = f[5], f[6], []byte(f[10])
	a.By.Kind, a.SignIn.Method = parseKind(f[4]), parseMethod(f[8])
	a.By.MaxLevel, _ = blocker.ParseLevel(f[7]) //nolint:errcheck // a bad level is left 0 and refused below
	a.SignIn.At, err = parseTime(f[9])
	switch {
	case err != nil:
		return malformedf("sign-in time")
	case !validKeyID(a.KeyID):
		return malformedf("key id")
	case a.BlockerID == "" || len(a.BlockerID) > maxBlockerID,
		a.Customer == "" || len(a.Customer) > eventlog.MaxFieldSize:
		return malformedf("blocker id or customer")
	case len(f[3]) != len(a.Fingerprint) || len(a.Signature) != ed25519.SignatureSize:
		return malformedf("fingerprint or signature size")
	case a.By.Kind == 0 || a.SignIn.Method == 0 || a.By.MaxLevel == 0:
		return malformedf("answerer kind, level or sign-in method")
	case !validText(a.By.Issuer, MaxIssuerSize) || len(a.By.Issuer) > MaxIssuerSize,
		!validText(a.By.Subject, MaxSubjectSize) || len(a.By.Subject) > MaxSubjectSize:
		return malformedf("answerer issuer or subject")
	}
	copy(a.Fingerprint[:], f[3])
	return nil
}

// cutStr reads one length-prefixed string from the front of b.
func cutStr(b []byte) (s string, rest []byte, ok bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n, b := int64(binary.BigEndian.Uint32(b)), b[4:]
	if n > int64(len(b)) {
		return "", nil, false
	}
	return string(b[:n]), b[n:], true
}

// parseTime parses a time in the one form formatTime writes.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil || formatTime(t) != s {
		return time.Time{}, fmt.Errorf("%w: time", ErrMalformed)
	}
	return t, nil
}

func parseKind(s string) Kind {
	for k := Person; k <= Judgment; k++ {
		if k.String() == s {
			return k
		}
	}
	return 0
}

func parseMethod(s string) Method {
	for m := OIDC; m <= CheckedProposal; m++ {
		if m.String() == s {
			return m
		}
	}
	return 0
}

// validKeyID reports whether id has the form KeyIDOf gives.
func validKeyID(id string) bool {
	hexPart, ok := strings.CutPrefix(id, keyIDPrefix)
	return ok && len(hexPart) == 24 && strings.Trim(hexPart, "0123456789abcdef") == ""
}

func malformedf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrMalformed}, args...)...)
}

// errLineBreak is decodeBase64URL's error for a CR or LF in its input.
var errLineBreak = errors.New("a line break in base64url")

// decodeBase64URL reads unpadded base64url, written only one way. Go's
// decoders skip CR and LF even in strict mode, which would let one token
// or key be written in many ways, so those are refused here.
func decodeBase64URL(s string) ([]byte, error) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, errLineBreak
	}
	return base64.RawURLEncoding.Strict().DecodeString(s)
}
