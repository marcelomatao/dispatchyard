package verify

import (
	"errors"
	"strings"
	"testing"
)

// Every answer in the fixtures is read, except those the fixtures say are
// malformed, which are refused as malformed.
func TestParseOnTheFixtures(t *testing.T) {
	for _, c := range readFixtures(t).Cases {
		if strings.HasPrefix(c.Name, "blocker copy: ") {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			_, err := parse(c.Answer)
			if c.Verdict != "malformed" {
				if err != nil {
					t.Errorf("parse: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("parse: %v, want ErrMalformed", err)
			}
		})
	}
}

// The token's fields come back as the broker wrote them.
func TestParseReadsTheToken(t *testing.T) {
	c := readFixtures(t).Cases[0]
	tk, err := parse(c.Answer)
	if err != nil {
		t.Fatal(err)
	}
	if tk.blockerID != c.BlockerID || tk.customer != c.Blocker.Customer || tk.kind != "person" ||
		tk.method != "oidc" || tk.maxLevel != "D" || tk.issuer != "https://id.example.com" ||
		tk.subject != "user-123" || tk.signInAtRaw != "2026-12-18T09:50:00Z" || len(tk.signature) != 64 {
		t.Errorf("token %+v", tk)
	}
}

// A token has one written form: a CR or LF anywhere in it, which Go's
// base64 decoder would skip, makes it malformed.
func TestParseRefusesALineBreak(t *testing.T) {
	c := readFixtures(t).Cases[0]
	for _, br := range []string{"\n", "\r", "\r\n"} {
		a := c.Answer
		a.Signature = a.Signature[:30] + br + a.Signature[30:]
		if _, err := parse(a); !errors.Is(err, ErrMalformed) {
			t.Errorf("parse with %q in the token: %v, want ErrMalformed", br, err)
		}
	}
}
