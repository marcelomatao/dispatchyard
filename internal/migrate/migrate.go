// Package migrate loads a store's schema migrations: plain SQL files built
// into the binary, numbered from 1, applied in order and never undone. Each
// store applies them its own way, one transaction per migration, and records
// the version it reached.
package migrate

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// ErrInvalid is returned by Load for a set of migration files that is not
// numbered 0001, 0002 and so on with no gap, or that holds anything else.
var ErrInvalid = errors.New("migrate: invalid migration set")

// Migration is one forward-only schema change.
type Migration struct {
	Version int    // its number, from 1
	Name    string // its file name
	SQL     string
}

// fileName is the form of a migration file: a four-digit version, then a
// lower-case name.
var fileName = regexp.MustCompile(`^([0-9]{4})_[a-z0-9_]+\.sql$`)

// Load reads the migrations in dir of fsys, in version order. Every entry in
// dir must be a migration file, the versions must run from 1 with no gap or
// repeat, and no file may be empty.
func Load(fsys fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: %s holds no migration", ErrInvalid, dir)
	}
	out := make([]Migration, 0, len(entries))
	for i, e := range entries { // ReadDir sorts by name, so by version
		m := fileName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			return nil, fmt.Errorf("%w: %s is not a migration file NNNN_name.sql", ErrInvalid, e.Name())
		}
		v, err := strconv.Atoi(m[1])
		if err != nil || v != i+1 {
			return nil, fmt.Errorf("%w: %s is in place %d; versions run from 1 with no gap", ErrInvalid, e.Name(), i+1)
		}
		sql, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("migrate: %w", err)
		}
		if strings.TrimSpace(string(sql)) == "" {
			return nil, fmt.Errorf("%w: %s is empty", ErrInvalid, e.Name())
		}
		out = append(out, Migration{Version: v, Name: e.Name(), SQL: string(sql)})
	}
	return out, nil
}

// Latest returns the highest version in migrations, or 0 for none.
func Latest(migrations []Migration) int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].Version
}
