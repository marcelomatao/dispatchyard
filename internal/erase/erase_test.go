package erase_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

var now = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

func person(name string, top role.Level, r role.Role) role.Identity {
	return role.NewIdentity(name, top, r).WithSignIn(role.SignIn{Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: name, At: now.Add(-time.Minute)})
}

// yard is a broker's log and keys with two customers, each with two answered
// blockers, a rule and notes.
type yard struct {
	store    *memory.Store
	keys     *sealing.Keyring
	erase    *erase.Service
	answers  *answer.Service
	rules    *rules.Service
	notes    *judgment.NotesService
	blockers map[eventlog.CustomerID][]string
	rule     map[eventlog.CustomerID]string
}

func newYard(t *testing.T) *yard {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	clock := func() time.Time { return now }
	master, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	must(err)
	signer, err := answer.GenerateKeyFile(filepath.Join(t.TempDir(), "answer.key"))
	must(err)
	y := &yard{store: memory.New(), keys: sealing.NewKeyring(master, sealing.NewMemoryKeyStore()),
		blockers: map[eventlog.CustomerID][]string{}, rule: map[eventlog.CustomerID]string{}}
	y.erase = erase.NewService(y.store, y.keys, clock)
	y.answers = answer.NewService(y.store, y.keys, signer, answer.ServiceOptions{Clock: clock})
	y.rules = rules.NewService(y.store, y.keys, rules.Options{Clock: clock})
	y.notes = judgment.NewNotesService(y.store, y.keys, clock)
	raise := blocker.NewService(y.store, y.keys, blocker.Options{Clock: clock})
	ana := person("ana@example.test", role.LevelD, role.Operator)
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		s, err := agentsession.New(y.store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: c, Name: "bot"}, "")
		must(err)
		for _, q := range []string{"Call Maria?", "Ship it?"} {
			b, err := raise.Raise(t.Context(), blocker.Caller{Agent: "bot", Customer: c}, blocker.Input{SessionID: s.ID, Question: q, HoldsUp: "x", Level: "A"})
			must(err)
			by, signIn, err := answer.ForPerson(ana, blocker.LevelA, now, 0)
			must(err)
			_, err = y.answers.Answer(t.Context(), answer.Given{Customer: c, BlockerID: b.ID, Text: "yes", By: by, SignIn: signIn})
			must(err)
			y.blockers[c] = append(y.blockers[c], b.ID)
		}
		_, err = y.rules.Propose(t.Context(), ana, c, []rules.Rule{{Kind: "k", Repo: "r", Options: []string{"a", "b"}, Answer: "a", Reason: "Maria said so"}})
		must(err)
		rs, err := y.rules.List(t.Context(), c)
		must(err)
		y.rule[c] = rs[0].ID
		must(y.notes.Write(t.Context(), ana, c, 0, "Ask Maria first."))
	}
	return y
}

func (y *yard) sound(t *testing.T, c eventlog.CustomerID) eventlog.Anchor {
	t.Helper()
	h, err := verify.Log(t.Context(), y.store, c, verify.Options{})
	if err != nil {
		t.Errorf("%s's log: %v", c, err)
	}
	return h
}

// A removed blocker, rule or version of the notes opens no more, and the
// rest of the customer's do, and every other customer's. The log's chain
// holds, and says who removed what. A removal repeated logs nothing new.
func TestRecord(t *testing.T) {
	y := newYard(t)
	gone, kept := y.blockers["acme"][0], y.blockers["acme"][1]
	for range 2 {
		for _, r := range []string{gone, y.rule["acme"], "notes-1"} {
			if err := y.erase.Record(t.Context(), "root@example.test", "acme", r); err != nil {
				t.Fatalf("remove %s: %v", r, err)
			}
		}
	}
	if _, _, err := y.answers.Blocker(t.Context(), "acme", gone); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("the removed blocker: %v", err)
	}
	if _, err := y.answers.Recorded(t.Context(), "acme", gone); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("its answer: %v", err)
	}
	if b, _, err := y.answers.Blocker(t.Context(), "acme", kept); err != nil || b.Question != "Ship it?" {
		t.Errorf("the other blocker: %q, %v", b.Question, err)
	}
	if rs, err := y.rules.List(t.Context(), "acme"); err != nil || len(rs) != 0 {
		t.Errorf("the rules: %+v, %v", rs, err)
	}
	if n, err := y.notes.Read(t.Context(), "acme"); err != nil || n.Text != "" || n.Version != 1 {
		t.Errorf("the notes: %+v, %v", n, err)
	}
	ana := person("ana@example.test", role.LevelD, role.Operator)
	if err := y.notes.Write(t.Context(), ana, "acme", 1, "New ones."); err != nil {
		t.Errorf("new notes: %v", err)
	}
	if n, err := y.rules.Propose(t.Context(), ana, "acme", []rules.Rule{{Kind: "k", Repo: "r", Options: []string{"a", "b"}, Answer: "a", Reason: "x"}}); err != nil || n != 1 {
		t.Errorf("a new rule in its place: %d, %v", n, err)
	}
	y.sound(t, "acme")
	events, err := y.store.Read(t.Context(), "acme", 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	removed := 0
	for _, e := range events {
		if e.Type == sealing.RecordRemovedType {
			removed++
			if e.Actor != "operator" || !bytes.Contains(e.Data, []byte(`"by":"root@example.test"`)) {
				t.Errorf("removed by %q, with %s", e.Actor, e.Data)
			}
		}
	}
	if removed != 3 {
		t.Errorf("%d removals are logged, want 3", removed)
	}
	for _, id := range y.blockers["globex"] {
		if _, _, err := y.answers.Blocker(t.Context(), "globex", id); err != nil {
			t.Errorf("another customer's blocker: %v", err)
		}
	}
	for r, want := range map[string]error{"blk_none": erase.ErrNoRecord, y.blockers["globex"][0]: erase.ErrNoRecord} {
		if err := y.erase.Record(t.Context(), "root", "acme", r); !errors.Is(err, want) {
			t.Errorf("remove %s: %v, want %v", r, err, want)
		}
	}
	if err := y.erase.Record(t.Context(), " ", "acme", kept); !errors.Is(err, erase.ErrNoName) {
		t.Errorf("with no name: %v", err)
	}
	if err := y.erase.Customer(t.Context(), "root", "nobody"); !errors.Is(err, erase.ErrNoCustomer) {
		t.Errorf("no such customer: %v", err)
	}
}

// Copies names the other records that a removed one was used in: the rule
// proposed from a blocker's answer, the blocker that a rule answered with its
// reason, and the other versions of the notes, without those removed.
func TestCopies(t *testing.T) {
	y := newYard(t)
	const c = eventlog.CustomerID("acme")
	clock := func() time.Time { return now }
	ana := person("ana@example.test", role.LevelD, role.Operator)
	s, err := agentsession.New(y.store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: c, Name: "bot-2"}, "")
	if err != nil {
		t.Fatal(err)
	}
	kind, repo := "retry", "acme/shop"
	raise := func() blocker.Blocker {
		t.Helper()
		raised, err := blocker.NewService(y.store, y.keys, blocker.Options{Clock: clock}).Raise(t.Context(), blocker.Caller{Agent: "bot-2", Customer: c},
			blocker.Input{SessionID: s.ID, Question: "Again?", HoldsUp: "x", Level: "A", Options: []string{"yes", "no"}, Kind: &kind, Repo: &repo})
		if err != nil {
			t.Fatal(err)
		}
		b, _, err := y.answers.Blocker(t.Context(), c, raised.ID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var answered []string
	for range rules.AnswersToPropose {
		b := raise()
		by, signIn, err := answer.ForPerson(ana, blocker.LevelA, now, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := y.answers.Answer(t.Context(), answer.Given{Customer: c, BlockerID: b.ID, Option: "yes", By: by, SignIn: signIn}); err != nil {
			t.Fatal(err)
		}
		answered = append(answered, b.ID)
	}
	if n, err := rules.NewProposer(y.rules, y.answers).Sweep(t.Context(), c); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	list, err := y.rules.List(t.Context(), c)
	if err != nil || len(list) != 2 {
		t.Fatalf("the rules: %+v, %v", list, err)
	}
	rule := list[1].ID
	if err := y.rules.Confirm(t.Context(), ana, c, rule, 1); err != nil {
		t.Fatal(err)
	}
	last := raise()
	if ok, err := rules.NewAnswers(y.rules, y.answers).Answer(t.Context(), last); err != nil || !ok {
		t.Fatalf("the rule's answer: %v, %v", ok, err)
	}
	for i, text := range []string{"Second.", "Third."} {
		if err := y.notes.Write(t.Context(), ana, c, i+1, text); err != nil {
			t.Fatal(err)
		}
	}
	copies := func(record string, want ...string) {
		t.Helper()
		if got, err := y.erase.Copies(t.Context(), c, record); err != nil || !slices.Equal(got, want) {
			t.Errorf("Copies of %s = %v, %v; want %v", record, got, err, want)
		}
	}
	copies(answered[1], rule)
	copies(rule, last.ID)
	copies(last.ID)
	copies(y.rule[c])
	copies("notes-2", "notes-1", "notes-3")
	for _, r := range []string{"notes-1", rule} {
		if err := y.erase.Record(t.Context(), "root", c, r); err != nil {
			t.Fatal(err)
		}
	}
	copies("notes-2", "notes-3")
	copies(answered[1])
	if err := y.erase.Customer(t.Context(), "root", c); err != nil {
		t.Fatal(err)
	}
	copies("notes-2")
}

// Everything of a removed customer opens no more, they get no new key, and
// their log still verifies; the other customer keeps all of theirs.
func TestCustomer(t *testing.T) {
	y := newYard(t)
	for range 2 {
		if err := y.erase.Customer(t.Context(), "root", "acme"); err != nil {
			t.Fatal(err)
		}
	}
	before := y.sound(t, "acme")
	for _, id := range y.blockers["acme"] {
		if _, _, err := y.answers.Blocker(t.Context(), "acme", id); !errors.Is(err, sealing.ErrKeyDestroyed) {
			t.Errorf("a blocker: %v", err)
		}
	}
	if err := y.keys.EnsureKey(t.Context(), "acme"); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("a new key: %v", err)
	}
	if err := y.erase.Record(t.Context(), "root", "acme", y.blockers["acme"][0]); err != nil || y.sound(t, "acme") != before {
		t.Errorf("one more of a removed customer's: %v", err)
	}
	if b, _, err := y.answers.Blocker(t.Context(), "globex", y.blockers["globex"][0]); err != nil || b.Question != "Call Maria?" {
		t.Errorf("the other customer's: %q, %v", b.Question, err)
	}
	events, err := y.store.Read(t.Context(), "acme", 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Type != sealing.KeyDestroyedType || last.Actor != "operator" || string(last.Data) != `{"by":"root"}` {
		t.Errorf("the last event: %s by %s, %s", last.Type, last.Actor, last.Data)
	}
}

// A removal that is in the log and whose key is still there, as after a
// crash, is finished by the next pass.
func TestFinish(t *testing.T) {
	y := newYard(t)
	broken := brokenKeys{y.keys}
	gone := y.blockers["acme"][0]
	if err := erase.NewService(y.store, broken, nil).Record(t.Context(), "root", "acme", gone); err == nil {
		t.Fatal("a key store that fails went unnoticed")
	}
	if err := erase.NewService(y.store, broken, nil).Customer(t.Context(), "root", "globex"); err == nil {
		t.Fatal("a key store that fails went unnoticed")
	}
	if _, _, err := y.answers.Blocker(t.Context(), "acme", gone); err != nil {
		t.Fatalf("before: %v", err)
	}
	for _, c := range []eventlog.CustomerID{"acme", "globex", "nobody"} {
		if err := y.erase.Finish(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := y.answers.Blocker(t.Context(), "acme", gone); !errors.Is(err, sealing.ErrRecordRemoved) {
		t.Errorf("after: %v", err)
	}
	if err := y.keys.EnsureKey(t.Context(), "globex"); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("the customer after: %v", err)
	}
}

// A removal that the keys here cannot do is refused before it is logged,
// also when the log has it already.
func TestRefusedBeforeItIsLogged(t *testing.T) {
	y := newYard(t)
	master, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	other := sealing.NewKeyring(master, sealing.NewMemoryKeyStore())
	refused := func(what string, want error, remove func() error) {
		t.Helper()
		before := y.sound(t, "acme")
		if err := remove(); !errors.Is(err, want) || y.sound(t, "acme") != before {
			t.Errorf("%s: %v, want %v and nothing logged", what, err, want)
		}
	}
	id := y.blockers["acme"][0]
	elsewhere := erase.NewService(y.store, other, nil)
	record := func() error { return elsewhere.Record(t.Context(), "root", "acme", id) }
	refused("another key store", erase.ErrNoKey, record)
	refused("another key store, everything", erase.ErrNoKey, func() error { return elsewhere.Customer(t.Context(), "root", "acme") })
	refused("no room", sealing.ErrNoRoom, func() error {
		return erase.NewService(y.store, fullKeys{y.keys}, nil).Record(t.Context(), "root", "acme", id)
	})
	if err := y.erase.Record(t.Context(), "root", "acme", id); err != nil {
		t.Fatal(err)
	}
	refused("removed already, another key store", erase.ErrNoKey, record)
	if has, err := other.HasKey(t.Context(), "acme"); err != nil || has {
		t.Errorf("the other key store has a key now: %v, %v", has, err)
	}
}

// fullKeys have no room for one more removal.
type fullKeys struct{ *sealing.Keyring }

func (fullKeys) CanRemove(context.Context, eventlog.CustomerID, string) error {
	return sealing.ErrNoRoom
}

// Finish looks at each removal once while the customer's key stays as it is,
// and at all of them again when it changed: another broker that removed a
// record from an older key may have brought one back.
func TestFinishLooksOnce(t *testing.T) {
	y := newYard(t)
	counting := &countingKeys{Keyring: y.keys}
	s := erase.NewService(y.store, counting, nil)
	looks := func(what string, want int) {
		t.Helper()
		counting.looked = 0
		for range 3 {
			if err := s.Finish(t.Context(), "acme"); err != nil {
				t.Fatal(err)
			}
		}
		if counting.looked != want {
			t.Errorf("%s: %d looks, want %d", what, counting.looked, want)
		}
	}
	for _, r := range y.blockers["acme"] {
		if err := s.Record(t.Context(), "root", "acme", r); err != nil {
			t.Fatal(err)
		}
	}
	looks("after two removals", 2)
	looks("later", 0)
	if err := y.erase.Record(t.Context(), "root", "acme", "notes-1"); err != nil { // by another process
		t.Fatal(err)
	}
	looks("after another key", 3)
	looks("later", 0)
}

type countingKeys struct {
	*sealing.Keyring
	looked int
}

func (k *countingKeys) StillOpen(ctx context.Context, c eventlog.CustomerID, records []string) ([]string, error) {
	k.looked += len(records)
	return k.Keyring.StillOpen(ctx, c, records)
}

type brokenKeys struct{ *sealing.Keyring }

var errBroken = errors.New("no space left")

func (brokenKeys) RemoveRecord(context.Context, eventlog.CustomerID, string) error { return errBroken }
func (brokenKeys) DestroyKey(context.Context, eventlog.CustomerID) error           { return errBroken }
