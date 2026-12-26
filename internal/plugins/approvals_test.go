package plugins

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	if !a.Local() {
		t.Error("a plugin with a program is not one the broker starts")
	}
	socket := func(extra string) string { return `{"plugins":[{"name":"slack"` + extra + `}]}` }
	if a, err = LoadApprovals(writeFile(t, dir, "sockets.json", socket(`,"socket":"/run/dy/slack.sock"`), 0o600)); err != nil || a.Local() {
		t.Errorf("a plugin with a socket: local %v, %v", a.Local(), err)
	}
	good := approvalsJSON(pub, "/usr/lib/dy/slack")
	for name, bad := range map[string]string{
		"a relative socket":    socket(`,"socket":"slack.sock"`),
		"too long a socket":    socket(`,"socket":"/` + strings.Repeat("s", maxSocketPath) + `"`),
		"a socket and grants":  socket(`,"socket":"/run/s","grants":{"channel":"#b"}`),
		"a socket and program": socket(`,"socket":"/run/s","program":"/usr/lib/dy/slack"`),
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
	m.Needs = append(m.Needs, Need{Name: "color", Kind: "setting", Optional: true})
	p.Grants = map[string]string{"channel": "#b", "token": secret}
	if got, err := p.granted(m); err != nil || len(got) != 2 {
		t.Errorf("an optional need not granted: %v, %v; want the others", got, err)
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

// A sandboxed plugin reads its own directory and the reads its approval
// names, and connects only to the ports of its manifest's network grants.
func TestRulesOfAPlugin(t *testing.T) {
	a := Approval{Name: "slack", Reads: []string{"/var/run/secrets/x"}}
	m := Manifest{Needs: []Need{
		{Name: "api", Kind: "network"}, {Name: "vault", Kind: "network"}, {Name: "token", Kind: "secret"},
		{Name: "ssh", Kind: "network"}, {Name: "web", Kind: "network"}, {Name: "test", Kind: "network"},
	}}
	grants := map[string]string{"api": "slack.com:443", "vault": "[::1]:8200", "token": "s3cret:99",
		"ssh": "192.0.2.5:22, 192.0.2.6:2222\n[::1]:2022",
		"web": "https://bao.example.com/v1", "test": "http://127.0.0.1:4711/api"}
	r, err := rulesOf("/run/dy/slack-1", a, m, grants)
	if err != nil || r.Dir != "/run/dy/slack-1" || !slices.Equal(r.Read, a.Reads) || !slices.Equal(r.TCP, []uint16{443, 8200, 22, 2222, 2022, 443, 4711}) {
		t.Errorf("rules %+v, %v", r, err)
	}
	// A grant with no port would leave the plugin reaching nothing.
	for _, bad := range []string{"", " , ", "nowhere", "192.0.2.5:22, nowhere", "the builders' ports, 192.0.2.5:22", "h:0", "h:70000"} {
		grants["ssh"] = bad
		if r, err := rulesOf("/run/dy/slack-1", a, m, grants); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ssh") {
			t.Errorf("network grant %q: rules %+v, %v; want ErrInvalid naming the grant", bad, r, err)
		}
	}
}

// Reads are clean absolute paths.
func TestApprovalReadsAreAbsolute(t *testing.T) {
	a := Approvals{Publishers: []Publisher{{Name: "acme", Key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}},
		Plugins: []Approval{{Name: "kube", Publisher: "acme", Program: "/p", Reads: []string{"relative/path"}}}}
	if err := a.check(); !errors.Is(err, ErrInvalid) {
		t.Errorf("check = %v, want ErrInvalid", err)
	}
	a.Plugins[0].Reads = []string{"/var/run/secrets/kubernetes.io/serviceaccount"}
	if err := a.check(); err != nil {
		t.Errorf("check = %v", err)
	}
}
