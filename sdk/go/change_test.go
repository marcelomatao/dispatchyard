package dispatchyard

import "testing"

// With no commit to start from, nothing is counted; a count git does not
// give as a number is unknown, never zero.
func TestChangeWithoutABaseOrANumber(t *testing.T) {
	if c := changeSince(t.Context(), t.TempDir(), ""); c != nil {
		t.Errorf("changeSince with no base = %+v, want nil", c)
	}
	for in, want := range map[string]bool{"12": true, "0": true, "-": false, "": false, "-3": false, "1e3": false} {
		if got := parseCount(in); (got != nil) != want {
			t.Errorf("parseCount(%q) = %v, want a count: %v", in, got, want)
		}
	}
	if n := parseCount("12"); *n != 12 {
		t.Errorf("parseCount(12) = %d", *n)
	}
}
