package verify

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// sliceLog is a log of one customer held as rows that the test may damage at
// will, which no real store allows through its API. Like the real stores, it
// returns rows in key order and fails with eventlog.ErrMalformed for a row
// whose key is not its event's seq, or that is listed in malformed.
type sliceLog struct {
	rows      []row // in key order
	malformed map[uint64]bool
	readErr   error
}

// row is a stored event and the seq it is stored under.
type row struct {
	key   uint64
	event eventlog.Event
}

func newSliceLog(events []eventlog.Event) *sliceLog {
	l := &sliceLog{}
	for _, e := range events {
		l.rows = append(l.rows, row{key: e.Seq, event: e})
	}
	return l
}

func (l *sliceLog) Append(context.Context, eventlog.Anchor, []eventlog.Event) error {
	return errors.New("read only")
}

func (l *sliceLog) Read(_ context.Context, _ eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if l.readErr != nil {
		return nil, l.readErr
	}
	var out []eventlog.Event
	for _, r := range l.rows {
		if r.key < from || len(out) == limit {
			continue
		}
		if l.malformed[r.key] || r.event.Seq != r.key {
			return nil, fmt.Errorf("row seq %d: %w", r.key, eventlog.ErrMalformed)
		}
		out = append(out, r.event)
	}
	return out, nil
}

func (l *sliceLog) Head(context.Context, eventlog.CustomerID) (eventlog.Anchor, error) {
	if len(l.rows) == 0 {
		return eventlog.Anchor{}, nil
	}
	return l.rows[len(l.rows)-1].event.Anchor(), nil
}

func (l *sliceLog) Wait(context.Context, eventlog.CustomerID, uint64) error {
	return errors.New("not supported")
}

// wantBreak fails unless err is a *Break for acme at seq.
func wantBreak(t *testing.T, err error, seq uint64) *Break {
	t.Helper()
	var b *Break
	if !errors.As(err, &b) {
		t.Fatalf("got %v, want a Break at seq %d", err, seq)
	}
	if b.Customer != "acme" || b.Seq != seq {
		t.Fatalf("got a break for %q at seq %d (%s), want acme at seq %d", b.Customer, b.Seq, b.Reason, seq)
	}
	return b
}

func memoryLog(t *testing.T, n int) (*memory.Store, []eventlog.Event) {
	t.Helper()
	s := memory.New()
	events := storetest.Events("acme", eventlog.Anchor{}, n)
	if n > 0 {
		if err := s.Append(t.Context(), eventlog.Anchor{}, events); err != nil {
			t.Fatal(err)
		}
	}
	return s, events
}

func TestLogAcceptsASoundLogAcrossPages(t *testing.T) {
	for _, n := range []int{0, 1, 2, 7, 10} {
		for _, size := range []int{0, 1, 2, 3, 10, 11} {
			t.Run(fmt.Sprintf("%d events, page %d", n, size), func(t *testing.T) {
				s, events := memoryLog(t, n)
				head, err := Log(t.Context(), s, "acme", Options{PageSize: size})
				if err != nil {
					t.Fatalf("verify a sound log: %v", err)
				}
				var want eventlog.Anchor
				if n > 0 {
					want = events[n-1].Anchor()
				}
				if head != want {
					t.Fatalf("head %+v, want %+v", head, want)
				}
			})
		}
	}
}

func TestLogNamesAChangedEventInTheMemoryStore(t *testing.T) {
	s := memory.New()
	events := storetest.Events("acme", eventlog.Anchor{}, 6)
	events[3].Actor = "forger" // the stored hash no longer covers the contents
	if err := s.Append(t.Context(), eventlog.Anchor{}, events); err != nil {
		t.Fatal(err)
	}
	_, err := Log(t.Context(), s, "acme", Options{PageSize: 2})
	b := wantBreak(t, err, 4)
	if !errors.Is(err, eventlog.ErrBrokenChain) {
		t.Errorf("a chain break does not wrap eventlog.ErrBrokenChain: %v", err)
	}
	if !strings.Contains(b.Error(), `"acme"`) || !strings.Contains(b.Error(), "seq 4") {
		t.Errorf("message %q does not name the customer and seq", b.Error())
	}
}

// Every kind of damage is named at the right seq whatever the page size, so
// the chain is carried across page boundaries.
func TestLogNamesTheFirstBreakAtAnyPageSize(t *testing.T) {
	const n = 9
	for k := 1; k <= n; k++ {
		for size := 1; size <= n+1; size++ {
			cases := map[string]struct {
				damage func(*sliceLog)
				want   uint64 // 0: still a sound chain
			}{
				"change": {func(l *sliceLog) { l.rows[k-1].event.Subject += "!" }, uint64(k)},
				"drop":   {func(l *sliceLog) { l.rows = append(l.rows[:k-1], l.rows[k:]...) }, unlessLast(k, n)},
				"swap with next": {func(l *sliceLog) {
					if k < n {
						l.rows[k-1].event, l.rows[k].event = l.rows[k].event, l.rows[k-1].event
					}
				}, unlessLast(k, n)},
				"insert": {func(l *sliceLog) {
					forged := l.rows[k-1].event
					forged.Actor = "forger"
					forged = forged.Seal(anchorBefore(l, k))
					for i := k - 1; i < n; i++ {
						l.rows[i].key++
					}
					l.rows = append(l.rows[:k-1], append([]row{{key: uint64(k), event: forged}}, l.rows[k-1:]...)...)
				}, uint64(k + 1)},
			}
			for name, tc := range cases {
				t.Run(fmt.Sprintf("%s %d page %d", name, k, size), func(t *testing.T) {
					log := newSliceLog(storetest.Events("acme", eventlog.Anchor{}, n))
					tc.damage(log)
					_, err := Log(t.Context(), log, "acme", Options{PageSize: size})
					if tc.want == 0 {
						if err != nil {
							t.Fatalf("got %v, want a sound chain", err)
						}
						return
					}
					wantBreak(t, err, tc.want)
				})
			}
		}
	}
}

// unlessLast is the seq a drop or swap at k breaks at: none at the last event,
// whose loss or move leaves a shorter sound chain.
func unlessLast(k, n int) uint64 {
	if k == n {
		return 0
	}
	return uint64(k)
}

func anchorBefore(l *sliceLog, seq int) eventlog.Anchor {
	if seq == 1 {
		return eventlog.Anchor{}
	}
	return l.rows[seq-2].event.Anchor()
}

// A row the store cannot decode is located by reading one row at a time, and
// an earlier break in the same page still comes first.
func TestLogLocatesARowThatDoesNotDecode(t *testing.T) {
	for size := 1; size <= 8; size++ {
		t.Run(fmt.Sprintf("page %d", size), func(t *testing.T) {
			log := newSliceLog(storetest.Events("acme", eventlog.Anchor{}, 8))
			log.malformed = map[uint64]bool{6: true}
			_, err := Log(t.Context(), log, "acme", Options{PageSize: size})
			b := wantBreak(t, err, 6)
			if !errors.Is(err, eventlog.ErrMalformed) {
				t.Errorf("the break does not wrap the store's error: %v", b.Err)
			}

			log.rows[2].event.Subject += "!"
			_, err = Log(t.Context(), log, "acme", Options{PageSize: size})
			wantBreak(t, err, 3)

			// A dropped row right before the bad one: the gap comes first.
			log = newSliceLog(storetest.Events("acme", eventlog.Anchor{}, 8))
			log.malformed = map[uint64]bool{6: true}
			log.rows = append(log.rows[:4], log.rows[5:]...)
			_, err = Log(t.Context(), log, "acme", Options{PageSize: size})
			wantBreak(t, err, 5)
		})
	}
}

func TestLogReturnsAReadErrorAsItIs(t *testing.T) {
	boom := errors.New("connection reset")
	_, err := Log(t.Context(), &sliceLog{readErr: boom}, "acme", Options{})
	var b *Break
	if !errors.Is(err, boom) || errors.As(err, &b) {
		t.Fatalf("got %v, want the read error and no Break", err)
	}
}

func TestLogRefusesANegativePageSize(t *testing.T) {
	if _, err := Log(t.Context(), memory.New(), "acme", Options{PageSize: -1}); err == nil {
		t.Fatal("a negative page size was accepted")
	}
}

// signedLog returns a memory log of n events with checkpoints at seqs.
func signedLog(t *testing.T, n int, seqs ...uint64) (*memory.Store, []eventlog.Event, Options) {
	t.Helper()
	s, events := memoryLog(t, n)
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := checkpoint.NewSigner("k1", key)
	if err != nil {
		t.Fatal(err)
	}
	v, err := checkpoint.NewVerifier(map[string]ed25519.PublicKey{"k1": signer.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	cps := checkpoint.NewMemoryStore()
	for _, seq := range seqs {
		cp, err := signer.Sign("acme", events[seq-1].Anchor(), time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if err := cps.Append(t.Context(), cp); err != nil {
			t.Fatal(err)
		}
	}
	return s, events, Options{PageSize: 3, Checkpoints: cps, Verifier: v}
}

func TestLogChecksCheckpointsWhenGiven(t *testing.T) {
	s, events, opts := signedLog(t, 8, 4, 8)
	head, err := Log(t.Context(), s, "acme", opts)
	if err != nil || head != events[7].Anchor() {
		t.Fatalf("verify a sound log and its checkpoints: %+v, %v", head, err)
	}

	// The last event changed and resealed: the chain alone cannot see it.
	tip := events[7]
	tip.Subject = "rewritten"
	resealed := append(append([]eventlog.Event(nil), events[:7]...), tip.Seal(events[6].Anchor()))
	log := newSliceLog(resealed)
	if _, err := Log(t.Context(), log, "acme", Options{}); err != nil {
		t.Fatalf("chain only: %v", err)
	}
	_, err = Log(t.Context(), log, "acme", opts)
	wantBreak(t, err, 8)
	if !errors.Is(err, checkpoint.ErrMismatch) {
		t.Errorf("got %v, want it to wrap checkpoint.ErrMismatch", err)
	}

	// Events dropped from the end, back past a checkpoint.
	_, err = Log(t.Context(), newSliceLog(events[:6]), "acme", opts)
	wantBreak(t, err, 8)
	if !errors.Is(err, checkpoint.ErrTruncated) {
		t.Errorf("got %v, want it to wrap checkpoint.ErrTruncated", err)
	}

	// A chain break is named by the chain, before any checkpoint is read.
	broken := append([]eventlog.Event(nil), events...)
	broken[1].Subject += "!"
	_, err = Log(t.Context(), newSliceLog(broken), "acme", opts)
	wantBreak(t, err, 2)
}

func TestLogNeedsAVerifierWithCheckpoints(t *testing.T) {
	s, _, opts := signedLog(t, 2, 2)
	opts.Verifier = nil
	if _, err := Log(t.Context(), s, "acme", opts); err == nil {
		t.Fatal("checkpoints with no verifier were accepted")
	}
}
