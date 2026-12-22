package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// keys machine-ca makes a CA the brokers load, its key for its owner only,
// prints where the files are, and never replaces them.
func TestKeysMachineCA(t *testing.T) {
	dir := t.TempDir()
	args := []string{"keys", "machine-ca", "--trust-domain", "dy.example.test", "--out", dir}
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d:\n%s", code, stderr.String())
	}
	cert, key := filepath.Join(dir, "machine-ca.crt"), filepath.Join(dir, "machine-ca.key")
	cb, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if ca, err := machine.LoadCA(cb, kb); err != nil || ca.TrustDomain().Name() != "dy.example.test" {
		t.Errorf("LoadCA = %v, %v", ca, err)
	}
	for _, want := range []string{cert, key, "machine_ca_cert_file", "sha256:"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, stdout.String())
		}
	}
	stderr.Reset()
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "exists") {
		t.Errorf("again: exit %d:\n%s", code, stderr.String())
	}
}

func TestKeysMachineCAUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"no out":          {"--trust-domain", "dy.example.test"},
		"no trust domain": {"--out", dir},
		"a bad name":      {"--trust-domain", "Not A Name", "--out", dir},
		"too long":        {"--trust-domain", "dy.example.test", "--out", dir, "--years", "31"},
		"an argument":     {"--trust-domain", "dy.example.test", "--out", dir, "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), append([]string{"keys", "machine-ca"}, args...), "dev", &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
}
