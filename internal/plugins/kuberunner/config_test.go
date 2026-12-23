package kuberunner

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testImage = "busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"

func TestConfigureNeedsAServiceAccountAndGoodGrants(t *testing.T) {
	sa := t.TempDir()
	good := map[string]string{"api": "https://kubernetes.default.svc", "namespace": "steps", "image": testImage,
		"nodes": "builder-1\nbuilder-2"}
	if _, err := configure(good, sa); err == nil {
		t.Error("configured with no service account")
	}
	for f, body := range map[string][]byte{"token": []byte("a-token"), "ca.crt": testCA(t)} {
		if err := os.WriteFile(filepath.Join(sa, f), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := configure(good, sa); err != nil {
		t.Fatalf("configure = %v", err)
	}
	for need, bad := range map[string]string{"api": "http://kubernetes.default.svc", "namespace": "Steps",
		"image": "busy box", "nodes": " ", "nodes ": "builder-1 Bad_Node"} {
		need = strings.TrimSpace(need)
		g := map[string]string{}
		for k, v := range good {
			g[k] = v
		}
		g[need] = bad
		if _, err := configure(g, sa); err == nil {
			t.Errorf("configured with %s = %q", need, bad)
		}
	}
}

// testCA is a new self-signed certificate, as PEM.
func testCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
