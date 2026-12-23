package plugins

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func approvalsJSON(key ed25519.PublicKey, program string) string {
	return `{"publishers":[{"name":"us","key":"` + base64.StdEncoding.EncodeToString(key) + `"}],` +
		`"plugins":[{"name":"slack","publisher":"us","program":"` + program + `",` +
		`"grants":{"channel":"#blockers"}}]}`
}

func TestLoadApprovals(t *testing.T) {
	pub, _ := newKey(t)
	dir := t.TempDir()
	a, err := LoadApprovals(writeFile(t, dir, "plugins.json", approvalsJSON(pub, "/usr/lib/dy/slack"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Plugins) != 1 || a.Plugins[0].Grants["channel"] != "#blockers" || len(a.keysOf("us")) != 1 {
		t.Fatalf("LoadApprovals = %+v", a)
	}
	if a.keysOf("them") != nil {
		t.Error("a publisher not in the file has a key")
	}
	good := approvalsJSON(pub, "/usr/lib/dy/slack")
	for name, bad := range map[string]string{
		"a relative program":   approvalsJSON(pub, "slack"),
		"an unclean program":   approvalsJSON(pub, "/usr/lib/../lib/dy/slack"),
		"an unknown publisher": strings.Replace(good, `"publisher":"us"`, `"publisher":"them"`, 1),
		"a short key":          strings.Replace(good, base64.StdEncoding.EncodeToString(pub), "AAAA", 1),
		"a plugin twice":       strings.Replace(good, `]}`, `,{"name":"slack","publisher":"us","program":"/x","grants":{}}]}`, 1),
		"an unknown key":       strings.Replace(good, `"grants"`, `"run_as":"root","grants"`, 1),
		"a key's case":         strings.Replace(good, `"program"`, `"Program"`, 1),
	} {
		if _, err := LoadApprovals(writeFile(t, dir, "bad.json", bad, 0o600)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// A plugin gets a value for each of its needs, and only those; it does
// not get one it was not granted, and a secret comes from its file.
func TestGranted(t *testing.T) {
	dir := t.TempDir()
	secret := writeFile(t, dir, "token", "xoxb-secret\n", 0o600)
	open := writeFile(t, dir, "open", "xoxb-secret\n", 0o644)
	m := Manifest{Name: "slack", Kind: "notifier", Version: "1", Needs: []Need{
		{Name: "channel", Kind: "setting"}, {Name: "token", Kind: "secret"}}}
	p := Approval{Name: "slack", Grants: map[string]string{"channel": "#b", "token": secret, "extra": "x"}}
	got, err := p.granted(m)
	if err != nil || len(got) != 2 || got["channel"] != "#b" || got["token"] != "xoxb-secret" {
		t.Fatalf("granted = %v, %v", got, err)
	}
	p.Grants = map[string]string{"channel": "#b"}
	if _, err := p.granted(m); !errors.Is(err, ErrNotApproved) || !strings.Contains(err.Error(), "token") {
		t.Errorf("a need not granted: %v, want ErrNotApproved naming it", err)
	}
	p.Grants = map[string]string{"channel": "#b", "token": open}
	if _, err := p.granted(m); !errors.Is(err, ErrInvalid) {
		t.Errorf("a secret others can read: %v, want ErrInvalid", err)
	}
	p.Grants = map[string]string{"channel": "#b", "token": "token"}
	if _, err := p.granted(m); !errors.Is(err, ErrInvalid) {
		t.Errorf("a secret's relative path: %v, want ErrInvalid", err)
	}
}
