package checkpoint

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateThenLoadKey(t *testing.T) {
	dir := t.TempDir()
	gen, err := GenerateKey(dir, "broker-1")
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for name, want := range map[string]fs.FileMode{"broker-1.key": 0o600, "broker-1.pub": 0o644} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if perm := info.Mode().Perm(); perm != want {
			t.Errorf("%s has mode %#o, want %#o", name, perm, want)
		}
	}
	loaded, err := LoadSigner(dir, "broker-1")
	if err != nil {
		t.Fatalf("load signer: %v", err)
	}
	if loaded.KeyID() != "broker-1" || !loaded.PublicKey().Equal(gen.PublicKey()) {
		t.Errorf("loaded signer %v does not match the generated one", loaded)
	}
	v, err := LoadVerifier(dir, "broker-1")
	if err != nil {
		t.Fatalf("load verifier: %v", err)
	}
	if err := v.Verify(mustSign(t, loaded, acme, testAnchor(5), testTime)); err != nil {
		t.Errorf("checkpoint by the loaded signer does not verify with the loaded key: %v", err)
	}
}

func TestGeneratedKeysDiffer(t *testing.T) {
	dir := t.TempDir()
	a, err := GenerateKey(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateKey(dir, "b")
	if err != nil {
		t.Fatal(err)
	}
	if a.PublicKey().Equal(b.PublicKey()) {
		t.Error("two generated keys are equal")
	}
}

func TestGenerateKeyRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	first, err := GenerateKey(dir, "broker-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateKey(dir, "broker-1"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second generate: err = %v, want fs.ErrExist", err)
	}
	loaded, err := LoadSigner(dir, "broker-1")
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.PublicKey().Equal(first.PublicKey()) {
		t.Error("the existing key file was changed")
	}
}

func TestGenerateKeyLeavesNoPrivateKeyWhenThePublicFileExists(t *testing.T) {
	dir := t.TempDir()
	pub := filepath.Join(dir, "broker-1.pub")
	if err := os.WriteFile(pub, []byte("someone else's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateKey(dir, "broker-1"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("generate: err = %v, want fs.ErrExist", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "broker-1.key")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("private key file left behind: stat err = %v", err)
	}
	if b, err := os.ReadFile(pub); err != nil || string(b) != "someone else's" {
		t.Errorf("the existing public key file was changed: %q, %v", b, err)
	}
}

func TestGenerateKeyRefusesABadID(t *testing.T) {
	for _, id := range []string{"", "../escape", "a/b", ".hidden"} {
		if _, err := GenerateKey(t.TempDir(), id); !errors.Is(err, ErrInvalid) {
			t.Errorf("generate %q: err = %v, want ErrInvalid", id, err)
		}
	}
}

func TestLoadSignerRefusesOpenPermissions(t *testing.T) {
	for _, perm := range []fs.FileMode{0o640, 0o604, 0o644, 0o660, 0o610} {
		t.Run(fmt.Sprintf("%#o", perm), func(t *testing.T) {
			dir := t.TempDir()
			if _, err := GenerateKey(dir, "k"); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(dir, "k.key"), perm); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadSigner(dir, "k"); !errors.Is(err, ErrKeyFileMode) {
				t.Errorf("load: err = %v, want ErrKeyFileMode", err)
			}
		})
	}
}

func TestLoadPublicKeyRefusesAFileOthersCanWrite(t *testing.T) {
	for _, perm := range []fs.FileMode{0o664, 0o646, 0o666} {
		t.Run(fmt.Sprintf("%#o", perm), func(t *testing.T) {
			dir := t.TempDir()
			if _, err := GenerateKey(dir, "k"); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(dir, "k.pub"), perm); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadPublicKey(dir, "k"); !errors.Is(err, ErrKeyFileMode) {
				t.Errorf("load: err = %v, want ErrKeyFileMode", err)
			}
		})
	}
}

func TestLoadKeyRefusesBadFiles(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	good, err := GenerateKey(t.TempDir(), "g")
	if err != nil {
		t.Fatal(err)
	}
	goodDER, err := x509.MarshalPKCS8PrivateKey(good.key)
	if err != nil {
		t.Fatal(err)
	}
	goodPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: goodDER})
	cases := map[string][]byte{
		"not pem":        []byte("not a key"),
		"empty":          nil,
		"wrong pem type": pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: goodDER}),
		"not ed25519":    pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}),
		"trailing data":  append(append([]byte(nil), goodPEM...), "extra"...),
		"bad der":        pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}}),
		"too long":       append(append([]byte(nil), goodPEM...), make([]byte, 8<<10)...),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "k.key"), content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadSigner(dir, "k"); !errors.Is(err, ErrKeyFileFormat) {
				t.Errorf("load: err = %v, want ErrKeyFileFormat", err)
			}
		})
	}
	t.Run("a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "k.key"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSigner(dir, "k"); !errors.Is(err, ErrKeyFileFormat) {
			t.Errorf("load: err = %v, want ErrKeyFileFormat", err)
		}
	})
}

func TestLoadKeyMissingFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadSigner(dir, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("load signer: err = %v, want fs.ErrNotExist", err)
	}
	if _, err := LoadVerifier(dir, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("load verifier: err = %v, want fs.ErrNotExist", err)
	}
}
