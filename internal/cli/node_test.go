package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// node runs the node agent: once the machine joined, its reports reach
// the broker's machines' view, and it stops cleanly when told.
func TestNodeRunsTheAgent(t *testing.T) {
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	store := memory.New()
	joins, err := join.NewService(store, join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	res := resource.NewService(store, nil)
	mux := http.NewServeMux()
	mux.Handle(join.JoinPath, joins.Handler())
	mux.Handle(join.RenewPath, joins.Handler())
	mux.Handle(node.ReportPath, node.ReportHandler(ca, nil, res))
	srv := httptest.NewUnstartedServer(mux)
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
	var stdout, stderr bytes.Buffer
	if exit := Run(t.Context(), []string{"node", "join", "--broker", srv.URL, "--code", code, "--dir", dir,
		"--broker-ca", brokerCA}, "dev", &stdout, &stderr); exit != 0 {
		t.Fatalf("node join: exit %d:\n%s", exit, stderr.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	var agentErr bytes.Buffer
	go func() {
		done <- Run(ctx, []string{"node", "--broker", srv.URL, "--dir", dir, "--broker-ca", brokerCA,
			"--disk", t.TempDir(), "--every", "1s"}, "dev", &stdout, &agentErr)
	}()
	deadline := time.Now().Add(10 * time.Second)
	reported := false
	for !reported && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if err := res.Read(t.Context(), "acme", func(v *resource.View) {
			for _, m := range v.Machines() {
				reported = reported || m.Name == "builder-1"
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if exit := <-done; exit != 0 {
		t.Errorf("node: exit %d", exit)
	}
	if !reported {
		t.Errorf("no report reached the broker:\n%s", agentErr.String())
	}
}

func TestNodeUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no broker":  {"node"},
		"http":       {"node", "--broker", "http://127.0.0.1:1"},
		"a user":     {"node", "--broker", "https://ana@127.0.0.1:1"},
		"too often":  {"node", "--broker", "https://127.0.0.1:1", "--every", "1ms"},
		"no CA file": {"node", "--broker", "https://127.0.0.1:1", "--broker-ca", filepath.Join(t.TempDir(), "none")},
	} {
		var stdout, stderr bytes.Buffer
		if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 2 {
			t.Errorf("%s: exit %d, want 2:\n%s", name, exit, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if exit := Run(t.Context(), []string{"node", "--broker", "https://127.0.0.1:1", "--dir", t.TempDir()},
		"dev", &stdout, &stderr); exit != 1 {
		t.Errorf("a folder with no identity: exit %d, want 1", exit)
	}
}
