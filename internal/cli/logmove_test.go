package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/move"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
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
	sealed, err := from.Keys.Encrypt(t.Context(), "shop", "r", []byte("a question"), []byte("b"))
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
	if got, err := localBroker(t, path("to")).Keys.Decrypt(t.Context(), "shop", "r", sealed, []byte("b")); err != nil || string(got) != "a question" {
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

// log remove makes one record's text unreadable, or all of a customer's, and
// the log still verifies and says who did it.
func TestLogRemove(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	b := localBroker(t, dir)
	s, err := agentsession.New(b.Log, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: "shop", Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, q := range []string{"Call Maria?", "Ship it?"} {
		r, err := blocker.NewService(b.Log, b.Keys, blocker.Options{}).Raise(t.Context(), blocker.Caller{Customer: "shop", Agent: "bot"},
			blocker.Input{SessionID: s.ID, Question: q, HoldsUp: "x", Level: "A"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	answers := answer.NewService(b.Log, b.Keys, nil, answer.ServiceOptions{})
	open := func(id string) error {
		_, _, err := answers.Blocker(t.Context(), "shop", id)
		return err
	}
	code, out, stderr := runCLI(t, "log", "remove", "--data-dir", dir, "--customer", "shop", "--record", ids[0], "--by", "ana@example.test")
	if code != 0 || !strings.Contains(out, "The log is sound") {
		t.Fatalf("exit %d, %s%s", code, out, stderr)
	}
	if err := open(ids[0]); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("the removed one: %v", err)
	}
	if err := open(ids[1]); err != nil {
		t.Errorf("the other: %v", err)
	}
	if strings.Contains(out, "may repeat") {
		t.Errorf("a blocker with no copies: %s", out)
	}
	ana := role.NewIdentity("ana@example.test", role.LevelD, role.Operator).WithSignIn(role.SignIn{Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: time.Now()})
	notes := judgment.NewNotesService(b.Log, b.Keys, nil)
	for i, text := range []string{"Ask Maria.", "Ask Maria first."} {
		if err := notes.Write(t.Context(), ana, "shop", i, text); err != nil {
			t.Fatal(err)
		}
	}
	if code, out, stderr = runCLI(t, "log", "remove", "--data-dir", dir, "--customer", "shop", "--record", "notes-2", "--by", "ana"); code != 0 || !strings.Contains(out, "may repeat what it says, and still open. Remove those that do:\n  notes-1\n") {
		t.Errorf("notes with an older version: exit %d, %s%s", code, out, stderr)
	}
	for name, tc := range map[string]struct {
		args []string
		code int
		says string
	}{
		"no customer":        {[]string{"--data-dir", dir, "--everything", "--by", "ana"}, 2, "--customer"},
		"nothing named":      {[]string{"--data-dir", dir, "--customer", "shop", "--by", "ana"}, 2, "--record, or --everything"},
		"both named":         {[]string{"--data-dir", dir, "--customer", "shop", "--record", ids[1], "--everything", "--by", "ana"}, 2, "--record, or --everything"},
		"nobody named":       {[]string{"--data-dir", dir, "--customer", "shop", "--everything"}, 2, "--by"},
		"no confirmation":    {[]string{"--data-dir", dir, "--customer", "shop", "--everything", "--by", "ana"}, 1, "nothing was removed"},
		"another confirmed":  {[]string{"--data-dir", dir, "--customer", "shop", "--everything", "--confirm", "ship", "--by", "ana"}, 2, "another customer"},
		"a record confirmed": {[]string{"--data-dir", dir, "--customer", "shop", "--record", ids[1], "--confirm", "shop", "--by", "ana"}, 2, "goes with --everything"},
		"no such record":     {[]string{"--data-dir", dir, "--customer", "shop", "--record", "blk_x", "--by", "ana"}, 1, "no such record"},
		"no such broker":     {[]string{"--data-dir", dir + "x", "--customer", "shop", "--everything", "--confirm", "shop", "--by", "ana"}, 1, "open the log"},
		"no such customer":   {[]string{"--data-dir", dir, "--customer", "none", "--everything", "--confirm", "none", "--by", "ana"}, 1, "no such customer"},
	} {
		if code, _, stderr := runCLI(t, append([]string{"log", "remove"}, tc.args...)...); code != tc.code || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: exit %d, %s", name, code, stderr)
		}
	}
	everything := []string{"--data-dir", dir, "--customer", "shop", "--everything", "--by", "ana"}
	typed := func(line string) (int, string) {
		var out bytes.Buffer
		return runLogRemove(t.Context(), everything, strings.NewReader(line), &out, &out), out.String()
	}
	if code, out := typed("ship\n"); code != 1 || open(ids[1]) != nil {
		t.Errorf("another id typed: exit %d, %s", code, out)
	}
	if code, out := typed("shop\n"); code != 0 {
		t.Fatalf("everything: exit %d, %s", code, out)
	}
	if code, out, stderr := runCLI(t, append([]string{"log", "remove", "--confirm", "shop"}, everything...)...); code != 0 {
		t.Errorf("everything again, confirmed by a flag: exit %d, %s%s", code, out, stderr)
	}
	if err := open(ids[1]); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("the other after everything went: %v", err)
	}
}
