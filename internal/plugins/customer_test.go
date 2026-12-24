package plugins

import "testing"

func TestGrantFor(t *testing.T) {
	granted := map[string]string{"openai": "shared", "acme/openai": "acme's", "globex/pg": "globex's"}
	for _, c := range []struct{ customer, name, want string }{
		{"acme", "openai", "acme's"},
		{"globex", "openai", "shared"},
		{"", "openai", "shared"},
		{"globex", "pg", "globex's"},
		{"acme", "pg", ""},
		{"", "pg", ""},
		// No request spells another customer's entry.
		{"acme", "globex/pg", ""},
		{"", "globex/pg", ""},
		{"globex/pg", "", ""},
		{"acme", "", ""},
	} {
		if got, ok := GrantFor(granted, c.customer, c.name); got != c.want || ok != (c.want != "") {
			t.Errorf("GrantFor(%q, %q) = %q, %v; want %q", c.customer, c.name, got, ok, c.want)
		}
	}
}

func TestGrantName(t *testing.T) {
	for s, want := range map[string]struct {
		customer, name string
		ok             bool
	}{
		"builder-1":      {"", "builder-1", true},
		"acme/builder-1": {"acme", "builder-1", true},
		"":               {"", "", false},
		"/builder-1":     {"", "builder-1", false},
		"acme/":          {"acme", "", false},
		"a/b/c":          {"a", "b/c", false},
	} {
		if c, n, ok := GrantName(s); c != want.customer || n != want.name || ok != want.ok {
			t.Errorf("GrantName(%q) = %q, %q, %v; want %+v", s, c, n, ok, want)
		}
	}
}
