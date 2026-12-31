package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/move"
)

// localBroker opens the data folder of a local broker, made when missing.
func localBroker(t *testing.T, dir string) move.Broker {
	t.Helper()
	log, err := openLocalLog(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	keys, err := openLocalKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	return move.Broker{Log: log, Keys: keys}
}

// A log exported from one local broker is taken in by another, with what is
// sealed in it. Both files are their owner's only, neither command writes
// over a file, and a log that is not the one to take in is refused.
func TestLogExportAndImport(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	from := localBroker(t, path("from"))
	if err := from.Log.Append(t.Context(), eventlog.Anchor{}, storetest.Events("shop", eventlog.Anchor{}, 9)); err != nil {
		t.Fatal(err)
	}
	sealed, err := from.Keys.Encrypt(t.Context(), "shop", []byte("a question"), []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runCLI(t, "log", "export", "--data-dir", path("from"), "--out", path("shop.log"), "--key-out", path("shop.key"))
	if code != 0 || !strings.Contains(out, `customer "shop": 9 events`) {
		t.Fatalf("export: exit %d, %s%s", code, out, stderr)
	}
	for _, f := range []string{"shop.log", "shop.key"} {
		if info, err := os.Stat(path(f)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", f, info, err)
		}
	}
	code, out, stderr = runCLI(t, "log", "import", "--data-dir", path("to"), "--customer", "shop", "--in", path("shop.log"), "--key", path("shop.key"))
	if code != 0 || !strings.Contains(out, "is sound, with 10 events") {
		t.Fatalf("import: exit %d, %s%s", code, out, stderr)
	}
	if got, err := localBroker(t, path("to")).Keys.Decrypt(t.Context(), "shop", sealed, []byte("b")); err != nil || string(got) != "a question" {
		t.Errorf("what was sealed: %q, %v", got, err)
	}
	other := localBroker(t, path("two"))
	for _, c := range []eventlog.CustomerID{"a", "b"} {
		if err := other.Log.Append(t.Context(), eventlog.Anchor{}, storetest.Events(c, eventlog.Anchor{}, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, stderr := runCLI(t, "log", "export", "--data-dir", path("two"), "--customer", "b", "--out", path("b.log"), "--key-out", path("b.key")); code != 0 {
		t.Fatalf("export b: exit %d, %s", code, stderr)
	}
	for name, tc := range map[string]struct {
		args []string
		code int
		says string
	}{
		"over a file":        {[]string{"export", "--data-dir", path("from"), "--out", path("shop.log"), "--key-out", path("new.key")}, 1, "file exists"},
		"over a key":         {[]string{"export", "--data-dir", path("from"), "--out", path("new.log"), "--key-out", path("shop.key")}, 1, "file exists"},
		"no such broker":     {[]string{"export", "--data-dir", path("none"), "--out", path("x"), "--key-out", path("y")}, 1, "open the log"},
		"two customers":      {[]string{"export", "--data-dir", path("two"), "--out", path("x"), "--key-out", path("y")}, 1, "customers a, b"},
		"unknown customer":   {[]string{"export", "--data-dir", path("two"), "--customer", "c", "--out", path("x"), "--key-out", path("y")}, 1, "log is empty"},
		"one file":           {[]string{"export", "--data-dir", path("two"), "--out", path("x"), "--key-out", path("x")}, 2, "two files"},
		"no broker":          {[]string{"export", "--out", path("x"), "--key-out", path("y")}, 2, "name one broker"},
		"two brokers":        {[]string{"import", "--data-dir", path("to"), "--config", "x", "--in", path("shop.log"), "--key", path("shop.key")}, 2, "name one broker"},
		"a reserved id":      {[]string{"export", "--data-dir", path("two"), "--customer", "_customers", "--out", path("x"), "--key-out", path("y")}, 1, "not a customer's id"},
		"no customer":        {[]string{"import", "--data-dir", path("three"), "--in", path("shop.log"), "--key", path("shop.key")}, 2, "with --customer"},
		"another customer":   {[]string{"import", "--data-dir", path("three"), "--customer", "a", "--in", path("shop.log"), "--key", path("shop.key")}, 1, `of "shop", not of "a"`},
		"a log of their own": {[]string{"import", "--data-dir", path("two"), "--customer", "b", "--in", path("b.log"), "--key", path("b.key")}, 1, "log of their own here"},
		"no key":             {[]string{"import", "--data-dir", path("to"), "--in", path("shop.log")}, 2, "name both files"},
		"the log as the key": {[]string{"import", "--data-dir", path("to"), "--customer", "shop", "--in", path("shop.key"), "--key", path("shop.log")}, 1, "transfer key"},
		"help":               {[]string{"import", "--help"}, 0, "under the same customer id"},
	} {
		if code, _, stderr := runCLI(t, append([]string{"log"}, tc.args...)...); code != tc.code || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: exit %d, %s", name, code, stderr)
		}
	}
	for _, f := range []string{"x", "y", "new.log", "new.key", "none"} {
		if _, err := os.Stat(path(f)); err == nil {
			t.Errorf("%s was left behind", f)
		}
	}
	if code, _, stderr := runCLI(t, "server", "--data-dir", path("from"), "--customer", "other", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
		"--metrics-addr", ""); code != 1 || !strings.Contains(stderr, "--customer shop") {
		t.Errorf("a broker for another customer on this log: exit %d, %s", code, stderr)
	}
	if code, _, stderr := runCLI(t, "server", "--data-dir", path("new"), "--customer", "Not An Id"); code != 2 || !strings.Contains(stderr, "is not an id") {
		t.Errorf("a customer that is no id: exit %d, %s", code, stderr)
	}
}
