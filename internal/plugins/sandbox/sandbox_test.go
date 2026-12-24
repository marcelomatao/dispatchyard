package sandbox

import (
	"slices"
	"testing"
)

func TestArgsAndParse(t *testing.T) {
	r := Rules{Dir: "/var/lib/dy/plugins/slack-1", Read: []string{"/etc/dy/extra"}, TCP: []uint16{443, 8200}}
	got, program, err := Parse(append(r.Args(), "--", "/var/lib/dy/plugins/slack-1/plugin"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != r.Dir || !slices.Equal(got.Read, r.Read) || !slices.Equal(got.TCP, r.TCP) ||
		!slices.Equal(program, []string{"/var/lib/dy/plugins/slack-1/plugin"}) {
		t.Errorf("Parse = %+v, %v", got, program)
	}
	for _, args := range [][]string{
		{"--", "/p"},
		{"--dir", "relative", "--", "/p"},
		{"--dir", "/d", "--read", "/a/../b", "--", "/p"},
		{"--dir", "/d", "--tcp", "0", "--", "/p"},
		{"--dir", "/d", "--tcp", "70000", "--", "/p"},
		{"--dir", "/d"},
	} {
		if _, _, err := Parse(args); err == nil {
			t.Errorf("Parse(%q) took it", args)
		}
	}
}
