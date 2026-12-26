package openbao

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// The manifest is one the host accepts, and names what Describe says.
func TestManifest(t *testing.T) {
	m, err := plugins.ParseManifest(Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != Name || m.Kind != Kind || m.Version != Version {
		t.Errorf("the manifest says %s %s %s, Describe %s %s %s", m.Name, m.Kind, m.Version, Name, Kind, Version)
	}
	needs := map[string]string{}
	for _, n := range m.Needs {
		needs[n.Name] = n.Kind
	}
	want := map[string]string{"address": "setting", "token": "secret", "accounts": "setting", "keys_through_broker": "setting", "secrets": "setting", "server": "network"}
	if len(needs) != len(want) {
		t.Errorf("needs %v, want %v", needs, want)
	}
	for k, v := range want {
		if needs[k] != v {
			t.Errorf("need %s is %q, want %q", k, needs[k], v)
		}
	}
}
