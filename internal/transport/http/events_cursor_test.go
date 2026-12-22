package httptransport

import (
	"maps"
	"strings"
	"testing"
)

func TestCursorString(t *testing.T) {
	for want, c := range map[string]cursor{
		"acme:12":                   {"acme": 12},
		"acme:12,globex:0":          {"globex": 0, "acme": 12},
		"a%2Cb%3Ac:3,local:7":       {"local": 7, "a,b:c": 3},
		"caf%C3%A9:1,z%20z:9":       {"café": 1, "z z": 9},
		"acme:18446744073709551615": {"acme": 1<<64 - 1},
	} {
		if got := c.String(); got != want {
			t.Errorf("%v.String() = %q, want %q", c, got, want)
		}
		back, err := parseCursor(want)
		if err != nil || !maps.Equal(back, c) {
			t.Errorf("parseCursor(%q) = %v, %v; want %v", want, back, err, c)
		}
	}
}

func TestParseCursorRefuses(t *testing.T) {
	for name, s := range map[string]string{
		"empty":                 "",
		"no position":           "acme",
		"no customer":           ":3",
		"an empty position":     "acme:",
		"a negative position":   "acme:-1",
		"a signed position":     "acme:+1",
		"a leading zero":        "acme:01",
		"not a number":          "acme:two",
		"too big":               "acme:18446744073709551616",
		"a repeat":              "acme:1,acme:2",
		"an empty entry":        "acme:1,,globex:2",
		"a trailing comma":      "acme:1,",
		"a bad escape":          "ac%zzme:1",
		"a line break":          "acme:1\n",
		"too many customers":    strings.Repeat("c:1,", maxStreamCustomers) + "z:1",
		"too long":              strings.Repeat("a", maxCursorBytes) + ":1",
		"a raw separator in it": "a:b:1",
	} {
		t.Run(name, func(t *testing.T) {
			if c, err := parseCursor(s); err == nil {
				t.Errorf("parseCursor(%q) = %v, want an error", s, c)
			}
		})
	}
}
