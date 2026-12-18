package blocker

import "testing"

func TestLevels(t *testing.T) {
	for want, s := range map[Level]string{LevelA: "A", LevelB: "B", LevelC: "C", LevelD: "D"} {
		got, err := ParseLevel(s)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", s, got, err, want)
		}
		if want.String() != s {
			t.Errorf("%v.String() = %q, want %q", want, want.String(), s)
		}
	}
	var zero Level
	if _, err := ParseLevel(zero.String()); err == nil {
		t.Error("the zero level parses")
	}
}
