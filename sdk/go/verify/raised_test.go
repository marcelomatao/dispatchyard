package verify

import (
	"errors"
	"testing"
)

// The SDK gives every raised case of the shared client fixtures its
// verdict.
func TestCheckRaisedOnTheFixtures(t *testing.T) {
	for _, c := range readFixtures(t).RaisedCases {
		t.Run(c.Name, func(t *testing.T) {
			_, err := CheckBlocker(c.BlockerID, c.Blocker)
			if err == nil {
				err = CheckRaised(c.Raised, c.Blocker)
			}
			if got := verdictOf(t, err); got != c.Verdict {
				t.Errorf("got %s (%v), the fixture says %s", got, err, c.Verdict)
			}
		})
	}
}

func TestMatchesMasked(t *testing.T) {
	tests := []struct {
		raised, recorded string
		want             bool
	}{
		{"same", "same", true},
		{"", "", true},
		{"a password=hunter2 b", "a password=[masked:password] b", true},
		{"key=abc", "key=[masked:credential]", true},
		{"[masked:x]", "[masked:x]", true},
		{"x", "[masked:a][masked:b]", false},
		{"xy", "[masked:a][masked:b]", true},
		{"ab", "a[masked:x]b", false},
		{"aXb", "a[masked:x]b", true},
		{"aXbYb", "a[masked:x]b", true},
		{"aXbYc", "a[masked:x]b", false},
		{"one SECRET two SECRET three", "one [masked:k] two [masked:k] three", true},
		{"one SECRET three", "one [masked:k] two [masked:k] three", false},
		{"prefix", "[masked:k]", true},
		{"secret at the end: s", "secret at the end: [masked:k]", true},
		{"secret at the end: ", "secret at the end: [masked:k]", false},
		{"Deploy?", "Deploy? [masked:password]", false},
		{"Deploy?", "Deploy to prod?", false},
		{"[masked:UPPER]", "[masked:UPPER]", true},
		{"z", "[masked:UPPER]", false},
	}
	for _, tc := range tests {
		if got := matchesMasked(tc.raised, tc.recorded); got != tc.want {
			t.Errorf("matchesMasked(%q, %q) = %t, want %t", tc.raised, tc.recorded, got, tc.want)
		}
	}
}

func TestCheckRaisedRefusesABadRaisedTime(t *testing.T) {
	c := readFixtures(t).RaisedCases[0]
	c.Raised.Evidence[0].SeenAt = "yesterday"
	if err := CheckRaised(c.Raised, c.Blocker); !errors.Is(err, ErrChangedBlocker) {
		t.Errorf("CheckRaised: %v, want ErrChangedBlocker", err)
	}
}
