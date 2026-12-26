package verify

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strings"
	"time"
)

// Limits of an answer, as SPEC.md and the output schema set them. Lengths in
// characters count Unicode code points; sizes count bytes.
const (
	maxOptionLen  = 200
	maxTextLen    = 4000
	maxNameLen    = 256
	maxNameSize   = 1000
	maxIssuerSize = 512
	maxSubject    = 255
	maxBlockerID  = 128
	maxCustomer   = 1024
	maxTokenLen   = 4096
	tokenPrefix   = "dya1."
	timeLayout    = "2006-01-02T15:04:05Z"
)

// The answerer kinds and sign-in methods, as SPEC.md names them.
const (
	kindPerson  = "person"
	kindAgent   = "agent"
	kindRule    = "rule"
	kindModel   = "judgment"
	methodOIDC  = "oidc"
	methodLocal = "local-socket"
	methodAgent = "agent-token"
	methodRule  = "confirmed-rule"
	methodModel = "checked-proposal"
)

// ways are the sign-in methods of each answerer kind.
var ways = map[string][]string{
	kindPerson: {methodOIDC, methodLocal}, kindAgent: {methodAgent}, kindRule: {methodRule}, kindModel: {methodModel},
}

func knownMethod(m string) bool {
	for _, w := range ways {
		if slices.Contains(w, m) {
			return true
		}
	}
	return false
}

// token is an answer's fields as read from the wire, its token's included.
type token struct {
	keyID, blockerID, customer      string
	fingerprint                     [sha256.Size]byte
	kind, issuer, subject, maxLevel string
	method                          string
	signInAt, answeredAt, expiresAt time.Time
	signInAtRaw                     string
	signature                       []byte
}

// parse reads a in the exact form SPEC.md gives, refusing anything else
// as Malformed.
func parse(a Answer) (token, error) {
	var tk token
	var ok bool
	switch {
	case !validLevel(a.Level):
		return tk, refuse(Malformed, "level")
	case a.Option == "" && a.Text == "",
		a.Option != "" && !validText(a.Option, maxOptionLen),
		a.Text != "" && !validText(a.Text, maxTextLen):
		return tk, refuse(Malformed, "option or text")
	case !validText(a.AnsweredBy, maxNameLen) || len(a.AnsweredBy) > maxNameSize:
		return tk, refuse(Malformed, "answered_by")
	}
	if tk.answeredAt, ok = parseTime(a.AnsweredAt); !ok {
		return tk, refuse(Malformed, "answered_at")
	}
	if tk.expiresAt, ok = parseTime(a.ExpiresAt); !ok {
		return tk, refuse(Malformed, "expires_at")
	}
	b64, ok := strings.CutPrefix(a.Signature, tokenPrefix)
	if !ok || len(a.Signature) > maxTokenLen {
		return tk, refuse(Malformed, "signature is not a dya1 token of at most 4096 characters")
	}
	// Go's base64 decoders skip CR and LF even in strict mode; a token
	// has one written form, so those are refused first.
	payload, err := base64.RawURLEncoding.Strict().DecodeString(b64)
	if err != nil || strings.ContainsAny(b64, "\r\n") {
		return tk, refuse(Malformed, "signature is not unpadded base64url")
	}
	var f [11]string
	for i := range f {
		if f[i], payload, ok = getStr(payload); !ok {
			return tk, refuse(Malformed, "signature token is cut short")
		}
	}
	if len(payload) != 0 {
		return tk, refuse(Malformed, "signature token has bytes after its fields")
	}
	tk.keyID, tk.blockerID, tk.customer = f[0], f[1], f[2]
	tk.kind, tk.issuer, tk.subject, tk.maxLevel, tk.method = f[4], f[5], f[6], f[7], f[8]
	tk.signInAtRaw, tk.signature = f[9], []byte(f[10])
	if tk.signInAt, ok = parseTime(f[9]); !ok {
		return tk, refuse(Malformed, "sign-in time")
	}
	switch {
	case !validKeyID(tk.keyID):
		return tk, refuse(Malformed, "key id")
	case tk.blockerID == "" || len(tk.blockerID) > maxBlockerID || tk.customer == "" || len(tk.customer) > maxCustomer:
		return tk, refuse(Malformed, "blocker id or customer")
	case len(f[3]) != sha256.Size || len(tk.signature) != ed25519.SignatureSize:
		return tk, refuse(Malformed, "fingerprint or signature size")
	case ways[tk.kind] == nil, !validLevel(tk.maxLevel), !knownMethod(tk.method):
		return tk, refuse(Malformed, "answerer kind, level or sign-in method")
	case !validText(tk.issuer, maxIssuerSize) || len(tk.issuer) > maxIssuerSize,
		!validText(tk.subject, maxSubject) || len(tk.subject) > maxSubject:
		return tk, refuse(Malformed, "answerer issuer or subject")
	}
	copy(tk.fingerprint[:], f[3])
	return tk, nil
}

// parseTime parses s, which must be in the one form of an answer's times:
// RFC 3339, UTC, whole seconds.
func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(timeLayout, s)
	return t, err == nil && t.Format(timeLayout) == s
}

// validKeyID reports whether id is "ak_" and 24 lower-case hex digits.
func validKeyID(id string) bool {
	h, ok := strings.CutPrefix(id, "ak_")
	return ok && len(h) == 24 && strings.Trim(h, "0123456789abcdef") == ""
}
