package move

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

const acme = "acme"

var now = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

func master(t *testing.T) *sealing.MasterKey {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func broker(t *testing.T) Broker {
	t.Helper()
	return Broker{Log: memory.New(), Keys: sealing.NewKeyring(master(t), sealing.NewMemoryKeyStore())}
}

// exported is a broker with n events and a sealed field, and its export.
func exported(t *testing.T, n int) (from Broker, transfer *sealing.MasterKey, sealed, file []byte) {
	t.Helper()
	from, transfer = broker(t), master(t)
	if err := from.Log.Append(t.Context(), eventlog.Anchor{}, storetest.Events(acme, eventlog.Anchor{}, n)); err != nil {
		t.Fatal(err)
	}
	sealed, err := from.Keys.Encrypt(t.Context(), acme, "r", []byte("a question"), []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	about, err := Export(t.Context(), from, acme, transfer, &out, now, verify.Options{})
	if err != nil || about.Events != uint64(n) || about.Customer != acme {
		t.Fatalf("Export = %+v, %v", about, err)
	}
	return from, transfer, sealed, out.Bytes()
}

func head(t *testing.T, b Broker) eventlog.Anchor {
	t.Helper()
	h, err := b.Log.Head(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The log arrives as it was, under a chain that holds, with one event more
// that says where it came from; what was sealed opens there; and an import
// may be repeated, also after the log went on.
func TestMove(t *testing.T) {
	const n = 2*page + 7
	from, transfer, sealed, file := exported(t, n)
	to := broker(t)
	about, err := Import(t.Context(), to, transfer, bytes.NewReader(file), now)
	if err != nil || about.Events != n {
		t.Fatalf("Import = %+v, %v", about, err)
	}
	if h, err := verify.Log(t.Context(), to.Log, acme, verify.Options{}); err != nil || h.Seq != n+1 {
		t.Errorf("the log there: %+v, %v", h, err)
	}
	for seq := uint64(1); seq <= n; seq += 100 {
		a, aerr := from.Log.Read(t.Context(), acme, seq, 1)
		b, berr := to.Log.Read(t.Context(), acme, seq, 1)
		if aerr != nil || berr != nil || !bytes.Equal(a[0].MarshalCanonical(), b[0].MarshalCanonical()) {
			t.Errorf("event %d differs: %v, %v", seq, aerr, berr)
		}
	}
	if last, err := to.Log.Read(t.Context(), acme, n+1, 1); err != nil || last[0].Type != customer.ImportedType || !strings.Contains(string(last[0].Data), about.Head) {
		t.Errorf("the last event: %+v, %v", last, err)
	}
	if got, err := to.Keys.Decrypt(t.Context(), acme, "r", sealed, []byte("b")); err != nil || string(got) != "a question" {
		t.Errorf("what was sealed: %q, %v", got, err)
	}
	after := head(t, to)
	if err := to.Log.Append(t.Context(), after, storetest.Events(acme, after, 1)); err != nil {
		t.Fatal(err)
	}
	after = head(t, to)
	if _, err := Import(t.Context(), to, transfer, bytes.NewReader(file), now); err != nil || head(t, to) != after {
		t.Errorf("a second import: %v, and the log from %d to %d", err, after.Seq, head(t, to).Seq)
	}
}

// An import that stopped halfway goes on where it was.
func TestImportGoesOn(t *testing.T) {
	from, transfer, _, file := exported(t, page+50)
	to := broker(t)
	some, err := from.Log.Read(t.Context(), acme, 1, 70)
	if err != nil {
		t.Fatal(err)
	}
	if err := to.Log.Append(t.Context(), eventlog.Anchor{}, some); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), to, transfer, bytes.NewReader(file), now); err != nil || head(t, to).Seq != page+51 {
		t.Errorf("Import = %v, up to %d", err, head(t, to).Seq)
	}
}

// What was removed before a move stays removed after it, however many records
// that is.
func TestMoveKeepsRemovals(t *testing.T) {
	from, transfer, sealed, _ := exported(t, 2)
	for i := range 20 {
		if err := from.Keys.RemoveRecord(t.Context(), acme, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if _, err := Export(t.Context(), from, acme, transfer, &out, now, verify.Options{}); err != nil {
		t.Fatal(err)
	}
	to := broker(t)
	if _, err := Import(t.Context(), to, transfer, bytes.NewReader(out.Bytes()), now); err != nil {
		t.Fatal(err)
	}
	if _, err := to.Keys.Encrypt(t.Context(), acme, "7", []byte("x"), nil); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("a removed record there: %v", err)
	}
	if got, err := to.Keys.Decrypt(t.Context(), acme, "r", sealed, []byte("b")); err != nil || string(got) != "a question" {
		t.Errorf("another there: %q, %v", got, err)
	}
}

// Whatever is wrong with the file, the key or the customer's log here is
// refused before anything changes.
func TestImportRefuses(t *testing.T) {
	from, transfer, _, file := exported(t, 20)
	lines := bytes.SplitN(file, []byte("\n"), 3)
	join := func(a, b, c []byte) []byte { return bytes.Join([][]byte{a, b, c}, []byte("\n")) }
	flipped := func(at int) []byte {
		b := bytes.Clone(file)
		b[at] ^= 1
		return b
	}
	// A log changed and sealed anew by someone who has the file and no key.
	forged := memory.New()
	if err := forged.Append(t.Context(), eventlog.Anchor{}, storetest.Events(acme, eventlog.Anchor{}, 21)); err != nil {
		t.Fatal(err)
	}
	var other bytes.Buffer
	if _, err := Export(t.Context(), Broker{Log: forged, Keys: from.Keys}, acme, master(t), &other, now, verify.Options{}); err != nil {
		t.Fatal(err)
	}
	forgedLines := bytes.SplitN(other.Bytes(), []byte("\n"), 3)
	for name, tc := range map[string]struct {
		file     []byte
		transfer *sealing.MasterKey
		want     error
	}{
		"another transfer key":       {file, master(t), sealing.ErrMove},
		"empty":                      {nil, transfer, ErrFile},
		"no format":                  {join([]byte(`{"customer":"acme"}`), lines[1], lines[2]), transfer, ErrFile},
		"another customer":           {bytes.Replace(file, []byte(`"acme"`), []byte(`"evil"`), 1), transfer, ErrFile},
		"another date":               {bytes.Replace(file, []byte(`2026`), []byte(`2027`), 1), transfer, sealing.ErrMove},
		"cut short":                  {file[:len(file)-9], transfer, ErrFile},
		"something after the end":    {append(bytes.Clone(file), 'x'), transfer, ErrFile},
		"a changed event":            {flipped(len(file) - 200), transfer, ErrFile},
		"another log, the same key":  {join(forgedLines[0], lines[1], forgedLines[2]), transfer, sealing.ErrMove},
		"another log, the same head": {join(lines[0], lines[1], forgedLines[2]), transfer, ErrFile},
		"no key":                     {join(lines[0], []byte("!"), lines[2]), transfer, ErrFile},
	} {
		to := broker(t)
		if _, err := Import(t.Context(), to, tc.transfer, bytes.NewReader(tc.file), now); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		if h := head(t, to); h.Seq != 0 {
			t.Errorf("%s: %d events were appended", name, h.Seq)
		}
	}
	to := broker(t)
	if err := to.Log.Append(t.Context(), eventlog.Anchor{}, storetest.Events(acme, eventlog.Anchor{}, 3)[:1]); err != nil {
		t.Fatal(err)
	}
	own, err := customer.NewImported(acme, head(t, to), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := to.Log.Append(t.Context(), head(t, to), []eventlog.Event{own.Seal(head(t, to))}); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), to, transfer, bytes.NewReader(file), now); !errors.Is(err, ErrNotEmpty) || head(t, to).Seq != 2 {
		t.Errorf("a customer with a log here: %v", err)
	}
	to = broker(t)
	if err := to.Keys.EnsureKey(t.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), to, transfer, bytes.NewReader(file), now); !errors.Is(err, sealing.ErrKeyExists) || head(t, to).Seq != 0 {
		t.Errorf("a customer with a key here: %v", err)
	}
	if _, err := Export(t.Context(), broker(t), acme, transfer, &bytes.Buffer{}, now, verify.Options{}); !errors.Is(err, ErrEmpty) {
		t.Errorf("an export of nothing: %v", err)
	}
}

// A destroyed key stays destroyed after the move, and a customer who never
// had a key may still get one.
func TestMoveOfNoKey(t *testing.T) {
	for name, destroyed := range map[string]bool{"destroyed": true, "never made": false} {
		from, transfer, to := broker(t), master(t), broker(t)
		if err := from.Log.Append(t.Context(), eventlog.Anchor{}, storetest.Events(acme, eventlog.Anchor{}, 2)); err != nil {
			t.Fatal(err)
		}
		if destroyed {
			if err := from.Keys.DestroyKey(t.Context(), acme); err != nil {
				t.Fatal(err)
			}
		}
		var out bytes.Buffer
		if _, err := Export(t.Context(), from, acme, transfer, &out, now, verify.Options{}); err != nil {
			t.Fatal(err)
		}
		if _, err := Import(t.Context(), to, transfer, bytes.NewReader(out.Bytes()), now); err != nil {
			t.Fatal(err)
		}
		if err := to.Keys.EnsureKey(t.Context(), acme); errors.Is(err, sealing.ErrKeyDestroyed) != destroyed || !destroyed && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
