//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
)

// testDSNEnv names the superuser DSN of the test Postgres.
const testDSNEnv = "DISPATCHYARD_TEST_POSTGRES_DSN"

// clusterLog makes, in the test Postgres, a schema with an owner role and an
// app role of its own, sets it up by running the binary's migrate as the
// owner, as an operator would, and returns the app role's DSN, which the
// broker connects with, and the schema. All three are dropped when the test
// ends.
func clusterLog(t *testing.T) (appDSN, schema string) {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; CI must provide a Postgres", testDSNEnv)
		}
		t.Skipf("%s is not set; run `make pg-up` and `eval \"$(make -s pg-env)\"` to run the cluster tests", testDSNEnv)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	super, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	schema = "dy_e2e_" + hex.EncodeToString(suffix)
	owner, app := schema+"_owner", schema+"_app"
	id := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{"DROP SCHEMA IF EXISTS " + id(schema) + " CASCADE",
			"DROP ROLE IF EXISTS " + id(app), "DROP ROLE IF EXISTS " + id(owner)} {
			if _, err := super.Exec(ctx, sql); err != nil {
				t.Errorf("clean up: %s: %v", sql, err)
			}
		}
		_ = super.Close(ctx)
	})
	for _, sql := range []string{"CREATE ROLE " + id(owner) + " LOGIN PASSWORD 'test'",
		"CREATE ROLE " + id(app) + " LOGIN PASSWORD 'test'",
		"CREATE SCHEMA " + id(schema) + " AUTHORIZATION " + id(owner)} {
		if _, err := super.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	as := func(role string) string {
		return "postgres://" + role + ":test@" + cfg.Host + ":" + strconv.Itoa(int(cfg.Port)) +
			"/" + cfg.Database + "?sslmode=disable"
	}

	dsnFile := filepath.Join(t.TempDir(), "owner-dsn")
	if err := os.WriteFile(dsnFile, []byte(as(owner)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "migrate", "--postgres-schema", schema,
		"--app-role", app, "--postgres-dsn-file", dsnFile)
	cmd.Env = brokerEnv("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dispatchyard migrate: %v:\n%s", err, out)
	}
	return as(app), schema
}

// writeMasterKey writes a master key to path, readable by its owner only,
// as an operator makes one with head -c 32 /dev/urandom.
func writeMasterKey(t *testing.T, path string) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
}
