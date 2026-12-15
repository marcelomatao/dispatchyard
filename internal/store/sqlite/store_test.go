package sqlite

import (
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
)

func TestAppendSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	first := storetest.Events("acme", eventlog.Anchor{}, 3)
	if err := s.Append(t.Context(), eventlog.Anchor{}, first); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(t.Context(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close() //nolint:errcheck // test cleanup
	head, err := s.Head(t.Context(), "acme")
	if err != nil || head != first[2].Anchor() {
		t.Fatalf("head after reopen: got %+v, %v; want %+v", head, err, first[2].Anchor())
	}
	second := storetest.Events("acme", head, 2)
	if err := s.Append(t.Context(), head, second); err != nil {
		t.Fatalf("append after reopen: %v", err)
	}
	got, err := s.Read(t.Context(), "acme", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := append(first, second...); !reflect.DeepEqual(got, want) {
		t.Fatalf("read after reopen:\n got %+v\nwant %+v", got, want)
	}
	if err := eventlog.VerifyChain(eventlog.Anchor{}, got); err != nil {
		t.Fatalf("chain after reopen: %v", err)
	}
}

func TestReadRejectsNonPositiveLimit(t *testing.T) {
	s, _ := openTemp(t)
	for _, limit := range []int{0, -1} {
		if _, err := s.Read(t.Context(), "acme", 1, limit); !errors.Is(err, eventlog.ErrInvalid) {
			t.Errorf("read with limit %d: got %v, want ErrInvalid", limit, err)
		}
	}
}

func TestReadPastLargestSeq(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events("acme", eventlog.Anchor{}, 1)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read(t.Context(), "acme", math.MaxUint64, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("read from the largest seq: got %d events, %v; want none", len(got), err)
	}
	if err := s.Wait(t.Context(), "acme", math.MaxUint64); err == nil {
		t.Fatal("wait past the largest seq returned with no error")
	}
}

func TestReadDetectsRowThatDisagreesWithItsBody(t *testing.T) {
	cases := map[string]string{
		"seq":      "UPDATE events SET seq = 7 WHERE seq = 2",
		"customer": "UPDATE events SET customer = 'globex'",
		"hash":     "UPDATE events SET hash = zeroblob(32) WHERE seq = 2",
		"body":     "UPDATE events SET body = x'00' WHERE seq = 2",
	}
	for name, update := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := openTemp(t)
			if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events("acme", eventlog.Anchor{}, 2)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.writer.ExecContext(t.Context(), update); err != nil {
				t.Fatal(err)
			}
			customer := eventlog.CustomerID("acme")
			if name == "customer" {
				customer = "globex"
			}
			if _, err := s.Read(t.Context(), customer, 1, 10); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("read a tampered row: got %v, want ErrCorrupt", err)
			}
		})
	}
}

// A corrupt row is reported as a malformed event too, as the Postgres store
// reports it, so a caller can treat both stores alike.
func TestCorruptRowIsAMalformedEvent(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events("acme", eventlog.Anchor{}, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE events SET hash = zeroblob(32) WHERE seq = 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(t.Context(), "acme", 1, 10); !errors.Is(err, eventlog.ErrMalformed) || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("read a row whose hash column was changed: got %v, want ErrCorrupt and eventlog.ErrMalformed", err)
	}
}

func TestCustomersListsEachCustomerWithEvents(t *testing.T) {
	s, _ := openTemp(t)
	got, err := s.Customers(t.Context())
	if err != nil || len(got) != 0 {
		t.Fatalf("customers of an empty log: got %v, %v; want none", got, err)
	}
	for _, c := range []eventlog.CustomerID{"globex", "acme", "initech"} {
		if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events(c, eventlog.Anchor{}, 2)); err != nil {
			t.Fatal(err)
		}
	}
	got, err = s.Customers(t.Context())
	if want := []eventlog.CustomerID{"acme", "globex", "initech"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("customers: got %v, %v; want %v", got, err, want)
	}
}
