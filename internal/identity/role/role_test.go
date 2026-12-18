package role

import (
	"errors"
	"testing"
)

func TestParseRole(t *testing.T) {
	for _, r := range []Role{Viewer, Operator, Admin, Auditor} {
		got, err := ParseRole(r.String())
		if err != nil || got != r {
			t.Errorf("ParseRole(%q) = (%v, %v), want %v", r.String(), got, err, r)
		}
	}
	for _, s := range []string{"", "Viewer", "ADMIN", " operator", "owner", "root"} {
		if _, err := ParseRole(s); !errors.Is(err, ErrUnknown) {
			t.Errorf("ParseRole(%q) error = %v, want ErrUnknown", s, err)
		}
	}
}

func TestParseLevel(t *testing.T) {
	for _, l := range []Level{LevelA, LevelB, LevelC, LevelD} {
		got, err := ParseLevel(l.String())
		if err != nil || got != l {
			t.Errorf("ParseLevel(%q) = (%v, %v), want %v", l.String(), got, err, l)
		}
	}
	for _, s := range []string{"", "a", "E", "AB", "0", "1"} {
		if _, err := ParseLevel(s); !errors.Is(err, ErrUnknown) {
			t.Errorf("ParseLevel(%q) error = %v, want ErrUnknown", s, err)
		}
	}
	if LevelA >= LevelB || LevelB >= LevelC || LevelC >= LevelD {
		t.Error("levels are not ordered A < B < C < D")
	}
}
