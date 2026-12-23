//go:build integration

package cli

import (
	"bytes"
	"context"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// TestIntegrationANodeAgentJoinsAndReports runs a cluster broker on
// Postgres with the machines' port open, joins a machine with node join
// and a code from the log, and runs the node agent: its measured room
// reaches the customer's log as the machine's, by the machine.
func TestIntegrationANodeAgentJoinsAndReports(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	store := openAppLog(t, appDSN, schema)
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caDir := t.TempDir()
	if code := Run(t.Context(), []string{"keys", "machine-ca", "--trust-domain", td.Name(), "--out", caDir},
		"dev", new(bytes.Buffer), new(bytes.Buffer)); code != 0 {
		t.Fatalf("keys machine-ca: exit %d", code)
	}
	ca, _, err := config.LoadMachineCA(filepath.Join(caDir, "machine-ca.crt"), filepath.Join(caDir, "machine-ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	machinesAddr := make(chan string, 1)
	c := startTestClusterWith(t, server.AgentSessions{Store: store}, server.Checkpoints{}, func(cfg *server.ClusterConfig) {
		cfg.Machines = server.Machines{Listen: "127.0.0.1:0", CA: ca, Ready: func(a string) { machinesAddr <- a }}
	})
	t.Cleanup(c.stop)
	broker := "https://" + <-machinesAddr

	// The admin's code, as the board makes it, in the customer's log.
	admin, err := join.NewService(store, join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := admin.MakeCode(t.Context(), "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	brokerCA := filepath.Join(t.TempDir(), "broker-ca.crt")
	if err := os.WriteFile(brokerCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	var out, errs bytes.Buffer
	if exit := Run(t.Context(), []string{"node", "join", "--broker", broker, "--code", code, "--dir", dir,
		"--broker-ca", brokerCA}, "dev", &out, &errs); exit != 0 {
		t.Fatalf("node join: exit %d:\n%s", exit, errs.String())
	}
	if !strings.Contains(out.String(), "spiffe://dy.example.test/customer/acme/machine/builder-1") {
		t.Errorf("node join says:\n%s", out.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	var agentLog bytes.Buffer
	go func() {
		done <- Run(ctx, []string{"node", "--broker", broker, "--dir", dir, "--broker-ca", brokerCA, "--every", "1s"},
			"dev", new(bytes.Buffer), &agentLog)
	}()
	res := resource.NewService(store, nil)
	var got resource.MachineRoom
	deadline := time.Now().Add(15 * time.Second)
	for got.Name == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if err := res.Read(t.Context(), "acme", func(v *resource.View) {
			for _, m := range v.Machines() {
				if m.Name == "builder-1" {
					got = m
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if exit := <-done; exit != 0 {
		t.Errorf("node: exit %d:\n%s", exit, agentLog.String())
	}
	if got.Name == "" || got.ReportedBy != "machine:builder-1" || got.Memory.Total == 0 || got.CPU.Total == 0 {
		t.Errorf("the machine's room in the log: %+v\n%s", got, agentLog.String())
	}
}
