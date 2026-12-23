//go:build integration

package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// A cluster broker on Postgres, with the checkpoint key and folder its
// settings name, writes signed checkpoints of each customer's log to the
// folder, a last one when it stops, and log verify passes against them.
func TestIntegrationClusterWritesCheckpoints(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := answer.GenerateKeyFile(filepath.Join(dir, "answer.key")); err != nil {
		t.Fatal(err)
	}
	var made bytes.Buffer
	if code := Run(t.Context(), []string{"keys", "checkpoint", "--out", filepath.Join(dir, "dy-test.key")},
		"dev", &made, &made); code != 0 {
		t.Fatalf("keys checkpoint: exit %d:\n%s", code, made.String())
	}
	s := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: appDSN, PostgresSchema: schema,
		MasterKeyFile: filepath.Join(dir, "master.key"), KeysDir: filepath.Join(dir, "keys"),
		AnswerKeyFile:     filepath.Join(dir, "answer.key"),
		CheckpointKeyFile: filepath.Join(dir, "dy-test.key"), CheckpointDir: filepath.Join(dir, "checkpoints"),
	}
	checkpoints, err := openClusterCheckpoints(s)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoints.Signer.KeyID() != "dy-test" {
		t.Errorf("checkpoints are signed by key %q, want dy-test, the key file's name", checkpoints.Signer.KeyID())
	}
	ticks := make(chan time.Time)
	checkpoints.Policy, checkpoints.Ticks = checkpoint.Policy{Every: 100, Interval: time.Hour}, ticks
	sessions, _, closeSessions, err := openClusterSessions(t.Context(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := startTestClusterWith(t, sessions, checkpoints)
	closeAfter(t, b, closeSessions)

	acme := b.connect(t, "build-bot")
	callTool(t, acme, "register", map[string]any{})
	ticks <- time.Time{}
	ticks <- time.Time{} // returns once the first tick's checkpoints are written
	callTool(t, acme, "register", map[string]any{})
	b.stop()

	store, err := checkpoint.NewFolderStore(s.CheckpointDir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := store.List(t.Context(), "acme")
	if err != nil || len(list) != 2 || list[0].Anchor.Seq != 1 || list[1].Anchor.Seq != 2 {
		t.Fatalf("acme's checkpoints: %+v, %v; want one at seq 1 and, from the stop, one at seq 2", list, err)
	}

	var stdout, stderr bytes.Buffer
	t.Setenv(dsnEnv, appDSN)
	args := []string{"log", "verify", "--postgres-schema", schema, "--customer", "acme",
		"--checkpoints", s.CheckpointDir, "--checkpoint-key", filepath.Join(dir, "dy-test.pub")}
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), `customer "acme": sound, 2 events`) {
		t.Errorf("log verify: exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
}
