package httptransport

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A cursor a client sends back parses only with its entries in the one
// form the stream writes, in any order, and every cursor the stream writes parses back to itself, as a
// single line of the event stream.
func FuzzCursor(f *testing.F) {
	for _, s := range []string{
		"acme:12", "acme:12,globex:0", "a%2Cb%3Ac:3,local:7", "caf%C3%A9:1,z%20z:9",
		"acme:18446744073709551615", "acme:18446744073709551616", "acme:+1", "acme:-1",
		"ac%zzme:1", "ac%2cme:1", "a:b:1", "acme:1\n", "acme:1,", ",acme:1", "%00:1", "\xff:1",
		strings.Repeat("c:1,", maxStreamCustomers) + "z:1", strings.Repeat("a", maxCursorBytes) + ":1",
	} {
		f.Add(s, "acme", uint64(12))
	}
	f.Add("", "a,b:c\r\nid: forged", uint64(1<<64-1))
	f.Add("", "\xff\x00 é", uint64(0))
	f.Fuzz(func(t *testing.T, s, customer string, pos uint64) {
		if c, err := parseCursor(s); err == nil {
			if len(c) == 0 || len(c) > maxStreamCustomers {
				t.Fatalf("parseCursor(%q) names %d customers", s, len(c))
			}
			// The entries may come in any order, each in the one form the
			// stream writes.
			back, sent := strings.Split(c.String(), ","), strings.Split(s, ",")
			slices.Sort(back)
			slices.Sort(sent)
			if !slices.Equal(sent, back) {
				t.Fatalf("parseCursor(%q) took a form the stream does not write: it writes %q", s, c)
			}
		}
		if customer == "" {
			return
		}
		c := cursor{eventlog.CustomerID(customer): pos, "acme": 7}
		s = c.String()
		if strings.ContainsAny(s, "\r\n\x00") {
			t.Fatalf("the cursor %q would break the stream's id line", s)
		}
		if len(s) > maxCursorBytes {
			return
		}
		back, err := parseCursor(s)
		if err != nil || !maps.Equal(back, c) {
			t.Fatalf("parseCursor(%q) = %v, %v; want %v", s, back, err, c)
		}
	})
}
