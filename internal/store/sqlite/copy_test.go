package sqlite

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
)

// filesIn is each file of dir, with what is in it and when it was last
// written.
func filesIn(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = info.ModTime().String() + "\x00" + string(b)
	}
	return out
}

// A copy holds all of the log, what is only in the -wal file too, and leaves
// the log's folder as it was. Closing it leaves nothing behind.
func TestOpenCopyReadsTheLogAndWritesNothingToIt(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	s, path := openTemp(t)
	events := storetest.Events("acme", eventlog.Anchor{}, 5)
	if err := s.Append(t.Context(), eventlog.Anchor{}, events); err != nil {
		t.Fatal(err)
	}
	// As a broker that was killed leaves its log: the events are in the -wal
	// file, and there is no -shm file.
	left := filepath.Join(t.TempDir(), "log.db")
	for _, name := range []string{"", "-wal"} {
		b, err := os.ReadFile(path + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(left+name, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, at := range map[string]string{"of a broker that runs": path, "of one that was killed": left} {
		before := filesIn(t, filepath.Dir(at))
		c, err := OpenCopy(t.Context(), at)
		if err != nil {
			t.Fatalf("a log %s: %v", name, err)
		}
		got, err := c.Read(t.Context(), "acme", 1, 10)
		if err != nil || !reflect.DeepEqual(got, events) {
			t.Errorf("a log %s: read %d events, %v; want the 5 there are", name, len(got), err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("a log %s: close: %v", name, err)
		}
		if after := filesIn(t, filepath.Dir(at)); !reflect.DeepEqual(after, before) {
			t.Errorf("a log %s: its folder changed", name)
		}
	}
	if left := filesIn(t, temp); len(left) != 0 {
		t.Errorf("%d copies are left", len(left))
	}
}

// A copy made while a broker writes is whole, up to some event.
func TestOpenCopyWhileTheLogGrows(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s, path := openTemp(t)
	if _, err := s.writer.ExecContext(t.Context(), "PRAGMA wal_autocheckpoint = 20"); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1) // one: the writer's end
	go func() {
		var head eventlog.Anchor
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			events := storetest.Events("acme", head, 1)
			if err := s.Append(t.Context(), head, events); err != nil {
				done <- err
				return
			}
			head = events[0].Anchor()
		}
	}()
	for range 20 {
		c, err := OpenCopy(t.Context(), path)
		if err != nil {
			t.Error(err)
			break
		}
		events, err := c.Read(t.Context(), "acme", 1, 1_000_000)
		if err == nil {
			err = eventlog.VerifyChain(eventlog.Anchor{}, events)
		}
		if err != nil {
			t.Errorf("a copy with %d events: %v", len(events), err)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// The state that tells a copy to start over changes when events move from the
// -wal file to the database, and not when events are added.
func TestStateOfALog(t *testing.T) {
	s, path := openTemp(t)
	state := func() fileState {
		t.Helper()
		st, err := stateOf(path)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	var head eventlog.Anchor
	add := func() {
		t.Helper()
		events := storetest.Events("acme", head, 1)
		if err := s.Append(t.Context(), head, events); err != nil {
			t.Fatal(err)
		}
		head = events[0].Anchor()
	}
	add()
	before := state()
	add()
	if after := state(); after != before {
		t.Errorf("adding an event changed it: %+v, then %+v", before, after)
	}
	if _, err := s.writer.ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	moved := state()
	if moved == before {
		t.Error("moving the events to the database did not change it")
	}
	add()
	if again := state(); again == before || again == moved {
		t.Error("starting the -wal file over did not change it")
	}
}

func TestOpenCopyRefusesWhatOpenDoes(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	dir := t.TempDir()
	open, garbage := filepath.Join(dir, "open.db"), filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("this is no database, however long it goes on"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o644); err != nil { //nolint:gosec // the mode under test
		t.Fatal(err)
	}
	if _, err := OpenCopy(t.Context(), open); !errors.Is(err, ErrFileMode) {
		t.Errorf("a file that others may read: %v, want ErrFileMode", err)
	}
	if _, err := OpenCopy(t.Context(), garbage); err == nil {
		t.Error("a file that is no database was opened")
	}
	missing := filepath.Join(dir, "missing.db")
	if _, err := OpenCopy(t.Context(), missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file was made: %v", err)
	}
	if left := filesIn(t, temp); len(left) != 0 {
		t.Errorf("%d copies are left", len(left))
	}
}
