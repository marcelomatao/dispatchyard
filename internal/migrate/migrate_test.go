package migrate

import (
	"errors"
	"testing"
	"testing/fstest"
)

func file(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }

func TestLoadReadsMigrationsInOrder(t *testing.T) {
	fsys := fstest.MapFS{
		"m/0002_index.sql":  file("CREATE INDEX i ON t (x);"),
		"m/0001_events.sql": file("CREATE TABLE t (x int);"),
		"m/0003_more.sql":   file("ALTER TABLE t ADD y int;"),
	}
	got, err := Load(fsys, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d migrations, want 3", len(got))
	}
	for i, want := range []Migration{
		{Version: 1, Name: "0001_events.sql", SQL: "CREATE TABLE t (x int);"},
		{Version: 2, Name: "0002_index.sql", SQL: "CREATE INDEX i ON t (x);"},
		{Version: 3, Name: "0003_more.sql", SQL: "ALTER TABLE t ADD y int;"},
	} {
		if got[i] != want {
			t.Errorf("migration %d: got %+v, want %+v", i, got[i], want)
		}
	}
	if v := Latest(got); v != 3 {
		t.Errorf("latest %d, want 3", v)
	}
	if v := Latest(nil); v != 0 {
		t.Errorf("latest of none %d, want 0", v)
	}
}

func TestLoadRefusesABadSet(t *testing.T) {
	tests := map[string]fstest.MapFS{
		"no migration":       {"m/README": nil},
		"a gap":              {"m/0001_a.sql": file("x"), "m/0003_c.sql": file("x")},
		"not from 1":         {"m/0002_b.sql": file("x")},
		"a repeat":           {"m/0001_a.sql": file("x"), "m/0001_b.sql": file("x")},
		"a zero":             {"m/0000_a.sql": file("x"), "m/0001_b.sql": file("x")},
		"an unknown file":    {"m/0001_a.sql": file("x"), "m/notes.txt": file("x")},
		"a short number":     {"m/001_a.sql": file("x")},
		"no name":            {"m/0001.sql": file("x")},
		"an upper-case name": {"m/0001_Events.sql": file("x")},
		"an empty file":      {"m/0001_a.sql": file(" \n")},
		"a folder":           {"m/0001_a.sql": file("x"), "m/0002_b.sql/x": file("x")},
	}
	for name, fsys := range tests {
		t.Run(name, func(t *testing.T) {
			if got, err := Load(fsys, "m"); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %d migrations, %v; want ErrInvalid", len(got), err)
			}
		})
	}
	if _, err := Load(fstest.MapFS{}, "missing"); err == nil {
		t.Fatal("a missing folder loaded")
	}
}
