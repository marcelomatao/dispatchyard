package cli

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode/kubenodetest"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// node join trades a code for the machine's identity in one command and
// saves it for its owner only; a second join into the same folder, a
// reused code and a plain http broker are refused.
func TestNodeJoin(t *testing.T) {
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	joins, err := join.NewService(memory.New(), join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(joins.Handler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()
	brokerCA := filepath.Join(t.TempDir(), "broker-ca.crt")
	if err := os.WriteFile(brokerCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, err := joins.MakeCode(t.Context(), "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	args := []string{"node", "join", "--broker", srv.URL, "--code", code, "--dir", dir, "--broker-ca", brokerCA}
	var stdout, stderr bytes.Buffer
	if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 0 {
		t.Fatalf("exit %d:\n%s", exit, stderr.String())
	}
	if !strings.Contains(stdout.String(), "spiffe://dy.example.test/customer/acme/machine/builder-1") {
		t.Errorf("the output does not name the machine:\n%s", stdout.String())
	}
	id, err := join.LoadIdentity(dir)
	if err != nil || id.SPIFFEID != "spiffe://dy.example.test/customer/acme/machine/builder-1" {
		t.Errorf("the saved identity: %v, %v", id, err)
	}
	if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 2 {
		t.Errorf("into the same folder again: exit %d, want 2", exit)
	}
	args[7] = filepath.Join(t.TempDir(), "node")
	stderr.Reset()
	if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 1 || !strings.Contains(stderr.String(), "403") {
		t.Errorf("a reused code: exit %d:\n%s", exit, stderr.String())
	}
	// With --once, a folder that holds an identity is left as it is.
	stdout.Reset()
	if exit := Run(t.Context(), []string{"node", "join", "--broker", srv.URL, "--code-file", "/nonexistent", "--dir", dir, "--once"},
		"dev", &stdout, &stderr); exit != 0 || !strings.Contains(stdout.String(), "nothing to do") {
		t.Errorf("--once into a joined folder: exit %d, %q", exit, stdout.String())
	}
	// --code-file reads the code from a file.
	code2, _, err := joins.MakeCode(t.Context(), "acme", "person:root", "builder-2")
	if err != nil {
		t.Fatal(err)
	}
	codeFile := filepath.Join(t.TempDir(), "builder-2")
	if err := os.WriteFile(codeFile, []byte(code2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(t.TempDir(), "node")
	if exit := Run(t.Context(), []string{"node", "join", "--broker", srv.URL, "--code-file", codeFile, "--dir", dir2,
		"--broker-ca", brokerCA, "--once"}, "dev", &stdout, &stderr); exit != 0 {
		t.Errorf("--code-file: exit %d:\n%s", exit, stderr.String())
	}
	// With --once, an expired identity is no reason to do nothing: it
	// can no longer be renewed.
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, id.Key)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	mid, err := machine.ID(td, "acme", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ca.Issue(csr, mid, time.Now().Add(-2*time.Hour), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if id.Cert, err = x509.ParseCertificate(raw); err != nil {
		t.Fatal(err)
	}
	expired := filepath.Join(t.TempDir(), "node")
	if err := join.SaveIdentity(expired, id); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if exit := Run(t.Context(), []string{"node", "join", "--broker", srv.URL, "--code-file", codeFile, "--dir", expired, "--once"},
		"dev", &stdout, &stderr); exit != 1 || !strings.Contains(stderr.String(), "expired") {
		t.Errorf("--once with an expired identity: exit %d, %q", exit, stderr.String())
	}
	for name, bad := range map[string][]string{
		"a code and a token": {"node", "join", "--broker", srv.URL, "--code", code, "--token-file", codeFile},
		"no token file":      {"node", "join", "--broker", srv.URL, "--token-file", filepath.Join(t.TempDir(), "none")},
		"both codes":         {"node", "join", "--broker", srv.URL, "--code", code, "--code-file", codeFile},
		"no code file":       {"node", "join", "--broker", srv.URL, "--code-file", filepath.Join(t.TempDir(), "none")},
		"http":               {"node", "join", "--broker", "http://127.0.0.1:1", "--code", code},
		"a path":             {"node", "join", "--broker", srv.URL + "/x", "--code", code},
		"no code":            {"node", "join", "--broker", srv.URL},
	} {
		if exit := Run(t.Context(), bad, "dev", &stdout, &stderr); exit != 2 {
			t.Errorf("%s: exit %d, want 2", name, exit)
		}
	}
}

// A Kubernetes node joins with its pod's token and no code, each time its
// agent's pod starts: nothing happens while the identity lasts, and one that
// expired is replaced.
func TestNodeJoinWithAToken(t *testing.T) {
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, time.Now().Add(-3*time.Hour), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	east := kubenodetest.New(t, "east", "acme")
	nodes, err := kubenode.New([]kubenode.Cluster{east.Cluster}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ago := 2 * time.Hour
	joins, err := join.NewService(memory.New(), join.Options{CA: ca, Nodes: nodes, Clock: func() time.Time { return time.Now().Add(-ago) }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(joins.Handler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()
	brokerCA, token := filepath.Join(t.TempDir(), "broker-ca.crt"), filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(brokerCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte(east.Token(t, "node-1", time.Now())), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	args := []string{"node", "join", "--broker", srv.URL, "--token-file", token, "--dir", dir, "--broker-ca", brokerCA, "--once"}
	// The first join, two hours ago, gave a certificate that has expired;
	// the second replaces it, and the third has nothing to do.
	for i, want := range []string{"/machine/node-1", "joining again", "nothing to do"} {
		var stdout, stderr bytes.Buffer
		if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 0 || !strings.Contains(stdout.String(), want) {
			t.Fatalf("join %d: exit %d, %q, %s; want %q", i+1, exit, stdout.String(), stderr.String(), want)
		}
		ago = 0
	}
	id, err := join.LoadIdentity(dir)
	if err != nil || id.SPIFFEID != "spiffe://dy.example.test/customer/acme/machine/node-1" || !time.Now().Before(id.Cert.NotAfter) {
		t.Errorf("the saved identity: %+v, %v", id, err)
	}
}
