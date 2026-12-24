package kuberunner

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const testImage = "busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"

func TestConfigureNeedsAServiceAccountAndGoodGrants(t *testing.T) {
	sa := t.TempDir()
	good := map[string]string{"api": "https://kubernetes.default.svc", "namespace": "steps", "image": testImage,
		"nodes": "builder-1\nbuilder-2", "step_keys": "none"}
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
	good["nodes"] = "builder-1 acme/builder-2"
	if c, err := configure(good, sa); err != nil || !c.nodes["acme/builder-2"] {
		t.Fatalf("configure with one customer's node = %v", err)
	}
	for need, bad := range map[string]string{"api": "http://kubernetes.default.svc", "namespace": "Steps",
		"image": "busy box", "nodes": " ", "nodes ": "builder-1 Bad_Node", "nodes  ": "acme/", " nodes": "a/b/c", "step_keys": ""} {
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

// The runner takes a namespace only when it enforces Pod Security's
// restricted level, and says what to do when it cannot tell.
func TestCheckPodSecurity(t *testing.T) {
	ns := func(labels map[string]string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "steps", Labels: labels}}
	}
	for name, c := range map[string]struct {
		objects []runtime.Object
		forbid  bool
		says    string
	}{
		"restricted":   {objects: []runtime.Object{ns(map[string]string{enforceLabel: "restricted"})}},
		"baseline":     {objects: []runtime.Object{ns(map[string]string{enforceLabel: "baseline"})}, says: "label it"},
		"no label":     {objects: []runtime.Object{ns(nil)}, says: "label it"},
		"no namespace": {says: "read namespace steps"},
		"forbidden":    {forbid: true, says: "may not read namespace steps"},
	} {
		client := fake.NewClientset(c.objects...)
		if c.forbid {
			client.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "steps", errors.New("no"))
			})
		}
		err := (&config{client: client, namespace: "steps"}).checkPodSecurity(t.Context())
		switch {
		case c.says == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)):
			t.Errorf("%s: %v, want an error saying %q", name, err, c.says)
		}
	}
}
