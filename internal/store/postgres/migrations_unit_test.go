package postgres

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/migrate"
)

func TestEmbeddedMigrationsReachVersion(t *testing.T) {
	m, err := migrate.Load(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	if v := migrate.Latest(m); v != Version {
		t.Fatalf("the embedded migrations reach version %d, Version is %d", v, Version)
	}
}
