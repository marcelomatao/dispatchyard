package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

const manifest = `{"name":"slack","kind":"notifier","version":"1.0.0","needs":[` +
	`{"name":"channel","kind":"setting","why":"where blockers are posted"},` +
	`{"name":"token","kind":"secret","why":"to post as the app"},` +
	`{"name":"api","kind":"network","why":"Slack's API"}]}`

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// A signature covers the program and its manifest together: change
// either, or sign with a key no one trusts, and it does not check.
func TestSignAndVerify(t *testing.T) {
	pub, priv := newKey(t)
	other, otherPriv := newKey(t)
	program := []byte("\x7fELF a plugin")
	sig := Sign(priv, program, []byte(manifest))
	m, err := Verify([]ed25519.PublicKey{other, pub}, program, []byte(manifest), sig)
	if err != nil || m.Name != "slack" || len(m.Needs) != 3 {
		t.Fatalf("Verify = %+v, %v", m, err)
	}
	for name, c := range map[string]struct {
		program, manifest []byte
		sig               string
		keys              []ed25519.PublicKey
	}{
		"another program":  {[]byte("\x7fELF another"), []byte(manifest), sig, []ed25519.PublicKey{pub}},
		"another manifest": {program, []byte(manifest + " "), sig, []ed25519.PublicKey{pub}},
		"an untrusted key": {program, []byte(manifest), Sign(otherPriv, program, []byte(manifest)), []ed25519.PublicKey{pub}},
		"no signature":     {program, []byte(manifest), "", []ed25519.PublicKey{pub}},
		"no trusted keys":  {program, []byte(manifest), sig, nil},
	} {
		if _, err := Verify(c.keys, c.program, c.manifest, c.sig); !errors.Is(err, ErrUnsigned) {
			t.Errorf("%s: %v, want ErrUnsigned", name, err)
		}
	}
}

func TestParseManifestRefuses(t *testing.T) {
	for name, bad := range map[string]string{
		"no name":        `{"kind":"notifier","version":"1"}`,
		"unknown kind":   `{"name":"x","kind":"shell","version":"1"}`,
		"no version":     `{"name":"x","kind":"notifier"}`,
		"a need twice":   `{"name":"x","kind":"notifier","version":"1","needs":[{"name":"a","kind":"setting"},{"name":"a","kind":"secret"}]}`,
		"a need's kind":  `{"name":"x","kind":"notifier","version":"1","needs":[{"name":"a","kind":"root"}]}`,
		"an extra field": `{"name":"x","kind":"notifier","version":"1","run_as":"root"}`,
		"a key's case":   `{"name":"x","kind":"notifier","version":"1","Needs":[]}`,
		"two values":     `{"name":"x","kind":"notifier","version":"1"} {}`,
	} {
		if _, err := ParseManifest([]byte(bad)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}
