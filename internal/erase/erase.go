// Package erase removes what a customer, or one record of theirs, says: the
// text of blockers, answers, rules and notes, which the log holds sealed. The
// log itself is never changed. The key that opens the text is destroyed, so
// the hash chain still holds over bytes that nobody can read.
//
// A removal is an event first, by "operator", since whoever has the broker's
// keys can do it. The name they gave is in its data as they gave it. The key
// goes after it. Finish repeats every removal of a log, so one that a crash cut in two,
// or that another broker's removal undid in the shared key store, is done in
// the end.
package erase

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

var (
	// ErrNoRecord is returned for a record the customer's log does not have.
	ErrNoRecord = errors.New("erase: the customer has no such record")
	// ErrNoCustomer is returned for a customer with no log.
	ErrNoCustomer = errors.New("erase: no such customer")
	// ErrNoKey is returned when the key store has no key of a customer whose
	// log has sealed records: it is not the one they were sealed with.
	ErrNoKey = errors.New("erase: this customer's records are sealed, and the key store here has no key of theirs: use the settings and the keys folder of their broker")
	// ErrNoName is returned when nobody is named as the one who removes.
	ErrNoName = errors.New("erase: name who removes it")
)

const (
	schemaVersion = 1
	actor         = "operator"
	eventSource   = "/erase"
	maxName       = 256
	notesPrefix   = "notes-"
)

// Keys destroys the keys of what is removed; a *sealing.Keyring does.
type Keys interface {
	HasKey(ctx context.Context, c eventlog.CustomerID) (bool, error)
	CanRemove(ctx context.Context, c eventlog.CustomerID, record string) error
	RemoveRecord(ctx context.Context, c eventlog.CustomerID, record string) error
	Mark(ctx context.Context, c eventlog.CustomerID) (sealing.Mark, error)
	StillOpen(ctx context.Context, c eventlog.CustomerID, records []string) ([]string, error)
	DestroyKey(ctx context.Context, c eventlog.CustomerID) error
}

// Service removes texts and logs that it did. It is safe for concurrent use.
type Service struct {
	logs  *views.Logs[*view]
	keys  Keys
	clock func() time.Time

	mu        sync.Mutex
	destroyed map[eventlog.CustomerID]bool // destroyed again by this process
	checked   map[eventlog.CustomerID]checked
}

// checked is how many of a customer's removals, from the first, their key
// with this mark was seen not to open.
type checked struct {
	mark sealing.Mark
	n    int
}

// NewService returns a Service on store. A nil clock means time.Now.
func NewService(store eventlog.Store, keys Keys, clock func() time.Time) *Service {
	if clock == nil {
		clock = time.Now
	}
	return &Service{logs: views.NewLogs(store, newView), keys: keys, clock: clock,
		destroyed: make(map[eventlog.CustomerID]bool), checked: make(map[eventlog.CustomerID]checked)}
}

// Record removes the text of customer c's record, for by: a blocker with its
// answers, a rule with its versions, or one version of the notes for the
// judgment agent ("notes-N"). It may be repeated. A removal that the keys
// refuse, such as sealing.ErrOldKey, is not logged.
func (s *Service) Record(ctx context.Context, by string, c eventlog.CustomerID, record string) error {
	err := s.log(ctx, by, c, func(v *view) (string, string, error) {
		switch {
		case v.Destroyed || slices.Contains(v.Removed, record):
			return "", "", nil
		case !v.Records[record]:
			return "", "", ErrNoRecord
		}
		// One whose key was destroyed opens no more; the log then says so.
		if err := s.keys.CanRemove(ctx, c, record); err != nil && !errors.Is(err, sealing.ErrKeyDestroyed) {
			return "", "", err
		}
		return sealing.RecordRemovedType, record, nil
	})
	if err != nil {
		return err
	}
	return s.Finish(ctx, c)
}

// Customer removes every text of customer c, for by. It may be repeated. The
// customer never gets a new key, so nothing can be recorded for them that has
// a text.
func (s *Service) Customer(ctx context.Context, by string, c eventlog.CustomerID) error {
	err := s.log(ctx, by, c, func(v *view) (string, string, error) {
		if v.Destroyed {
			return "", "", nil
		}
		return sealing.KeyDestroyedType, "", nil
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.destroyed, c)
	s.mu.Unlock()
	return s.Finish(ctx, c)
}

// Copies returns the ids of customer c's other records that the log ties to
// record and that may repeat what it says, without those removed: the rules
// proposed from the answers to a blocker, the blockers that a rule answered,
// with its reason, and the other versions of the notes. What a person or an
// agent wrote elsewhere in words of their own is in none of these.
func (s *Service) Copies(ctx context.Context, c eventlog.CustomerID, record string) ([]string, error) {
	var out []string
	err := s.logs.Read(ctx, c, func(v *view) error {
		if v.Destroyed {
			return nil
		}
		out = slices.Clone(v.Copies[record])
		if strings.HasPrefix(record, notesPrefix) {
			for r := range v.Records {
				if strings.HasPrefix(r, notesPrefix) && r != record {
					out = append(out, r)
				}
			}
		}
		out = slices.DeleteFunc(out, func(r string) bool { return slices.Contains(v.Removed, r) })
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("erase: read the log: %w", err)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// log appends the event that what decides on, a type and the record removed,
// if any, after a look that the key to destroy is here.
func (s *Service) log(ctx context.Context, by string, c eventlog.CustomerID, what func(*view) (typ, record string, err error)) error {
	if by = strings.TrimSpace(by); by == "" || len(by) > maxName {
		return ErrNoName
	}
	err := s.logs.Append(ctx, c, func(v *view) ([]eventlog.Event, error) {
		if !v.Any {
			return nil, views.Refusal(ErrNoCustomer)
		}
		if len(v.Records) > 0 {
			if ok, err := s.keys.HasKey(ctx, c); err != nil || !ok {
				return nil, views.Refusal(cmp.Or(err, ErrNoKey))
			}
		}
		typ, record, err := what(v)
		if err != nil {
			return nil, views.Refusal(err)
		}
		if typ == "" {
			return nil, nil
		}
		e := eventlog.Event{ID: "evt_" + rand.Text(), Source: eventSource, Type: typ, Subject: string(c), Time: s.clock().UTC().Truncate(time.Second),
			DataContentType: "application/json", Customer: c, Actor: actor, SchemaVersion: schemaVersion}
		if e.Data, err = json.Marshal(removedData{Record: record, By: by}); err != nil {
			return nil, err
		}
		return []eventlog.Event{e}, e.Validate()
	})
	if err != nil {
		return fmt.Errorf("erase: record the removal: %w", err)
	}
	return nil
}

// Finish destroys the key of everything that customer c's log says was
// removed and that still opens. It looks at each removal once for as long as
// the customer's key stays as it is.
func (s *Service) Finish(ctx context.Context, c eventlog.CustomerID) error {
	var removed []string
	var destroyed bool
	if err := s.logs.Read(ctx, c, func(v *view) error { removed, destroyed = slices.Clone(v.Removed), v.Destroyed; return nil }); err != nil {
		return fmt.Errorf("erase: read the log: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if destroyed {
		if s.destroyed[c] {
			return nil
		}
		if err := s.keys.DestroyKey(ctx, c); err != nil {
			return fmt.Errorf("erase: %w", err)
		}
		s.destroyed[c] = true
		return nil
	}
	if len(removed) == 0 {
		return nil
	}
	// The mark is taken first: a key that changes later has another.
	mark, err := s.keys.Mark(ctx, c)
	switch {
	case errors.Is(err, sealing.ErrNoKey), errors.Is(err, sealing.ErrKeyDestroyed):
		return nil // no key here opens anything
	case err != nil:
		return fmt.Errorf("erase: %w", err)
	}
	from := 0
	if last := s.checked[c]; last.mark == mark {
		from = last.n
	}
	if from == len(removed) {
		return nil
	}
	open, err := s.keys.StillOpen(ctx, c, removed[from:])
	if err != nil {
		return fmt.Errorf("erase: %w", err)
	}
	for _, r := range open {
		if err := s.keys.RemoveRecord(ctx, c, r); err != nil {
			return fmt.Errorf("erase: %s: %w", r, err)
		}
	}
	if len(open) == 0 {
		s.checked[c] = checked{mark: mark, n: len(removed)}
	}
	return nil
}

// removedData is the data of a removal's event: the record, none when it is
// the whole customer, and who removed it by their own word.
type removedData struct {
	Record string `json:"record,omitempty"`
	By     string `json:"by"`
}

// view is which records a customer's log has, and which were removed. It is
// a views.View.
type view struct {
	Any     bool            `json:"any"`
	Records map[string]bool `json:"records"`
	// Copies are the records made from another one, by its id, but for the
	// notes'.
	Copies    map[string][]string `json:"copies"`
	Removed   []string            `json:"removed"`
	Destroyed bool                `json:"destroyed"`
}

func newView() *view { return &view{Records: map[string]bool{}, Copies: map[string][]string{}} }

// Apply is views.View's.
func (v *view) Apply(e eventlog.Event) error {
	v.Any = true
	var d struct {
		BlockerID string `json:"blocker_id"`
		RuleID    string `json:"rule_id"`
		Version   int    `json:"version"`
		// Answers are the blockers that a rule was proposed from.
		Answers []string `json:"answers"`
	}
	switch e.Type {
	case blocker.RaisedType, rules.ProposedType, judgment.NotesType:
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return fmt.Errorf("erase: %s at %d: %w", e.Type, e.Seq, err)
		}
	}
	switch e.Type {
	case blocker.RaisedType:
		v.Records[d.BlockerID] = true
	case rules.ProposedType:
		v.Records[d.RuleID] = true
		for _, b := range d.Answers {
			v.Copies[b] = append(v.Copies[b], d.RuleID)
		}
	case answer.RecordedType, answer.ReversedType:
		// One that does not decode only lacks a line in Copies.
		if b, by, err := answer.GivenBy(e); err == nil && rules.RuleOf(by) != "" {
			v.Copies[rules.RuleOf(by)] = append(v.Copies[rules.RuleOf(by)], b)
		}
	case judgment.NotesType:
		v.Records[notesPrefix+strconv.Itoa(d.Version)] = true
	case sealing.RecordRemovedType:
		r, err := sealing.RemovedRecord(e)
		if err != nil {
			return fmt.Errorf("erase: %w", err)
		}
		v.Removed = append(v.Removed, r)
	case sealing.KeyDestroyedType:
		v.Destroyed = true
	}
	return nil
}

// Snapshot is views.View's.
func (v *view) Snapshot() ([]byte, error) { return json.Marshal(v) }

// Restore is views.View's.
func (v *view) Restore(b []byte) error {
	next := newView()
	if err := json.Unmarshal(b, next); err != nil {
		return fmt.Errorf("erase: restore: %w", err)
	}
	*v = *next
	return nil
}
