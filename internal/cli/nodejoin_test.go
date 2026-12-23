package cli

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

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
	for name, bad := range map[string][]string{
		"http":    {"node", "join", "--broker", "http://127.0.0.1:1", "--code", code},
		"a path":  {"node", "join", "--broker", srv.URL + "/x", "--code", code},
		"no code": {"node", "join", "--broker", srv.URL},
	} {
		if exit := Run(t.Context(), bad, "dev", &stdout, &stderr); exit != 2 {
			t.Errorf("%s: exit %d, want 2", name, exit)
		}
	}
}
