// Package move takes a customer's log and key from one broker to another,
// such as from one person's machine to a cluster. The log goes as it is:
// the same events under the same customer id, so its hash chain, and every
// signature in it, holds on both sides.
//
// A move is a file and a transfer key. The file holds a line of JSON that
// says what is in it, the customer's data key sealed by the transfer key and
// bound to that line, and the events. The line names the hash of the last
// event, which the chain ties to every event before it. So whoever has only
// the file can neither read what is sealed in the log nor change anything
// unseen. Whoever has both has all of it.
package move

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

const (
	format = "dispatchyard-log/1"
	// page is how many events are read and appended at a time.
	page = 200
	// maxLine bounds the two lines before the events, and maxEvent one
	// event: its data, and room for its other fields.
	maxLine  = 4 << 10
	maxEvent = eventlog.MaxDataSize + 16*eventlog.MaxFieldSize
)

var (
	// ErrFile is returned for a file that is not a whole move, or that was
	// changed.
	ErrFile = errors.New("move: not a whole export")
	// ErrNotEmpty is returned by Import when the customer has another log
	// here.
	ErrNotEmpty = errors.New("move: the customer has another log here")
	// ErrEmpty is returned by Export for a customer with no events.
	ErrEmpty = errors.New("move: the customer's log is empty")
)

// Broker is one side of a move: where its logs and its customers' keys are.
type Broker struct {
	Log  eventlog.Store
	Keys *sealing.Keyring
}

// About says what a move holds.
type About struct {
	Format     string              `json:"format"`
	Customer   eventlog.CustomerID `json:"customer"`
	Events     uint64              `json:"events"`
	Head       string              `json:"head"` // the last event's hash, in hex
	ExportedAt time.Time           `json:"exported_at"`

	line, key []byte          // as read: the line itself, and the sealed key
	head      eventlog.Anchor // Events and Head
}

// Export writes customer c's log and key to w, with the key sealed by
// transfer. It checks the log's chain first, and against its checkpoints
// when check has them. It fails when the log has sealed fields and the
// customer has no key here. Events appended meanwhile stay behind, so stop
// the broker first.
func Export(ctx context.Context, from Broker, c eventlog.CustomerID, transfer *sealing.MasterKey, w io.Writer, now time.Time, check verify.Options) (About, error) {
	head, err := verify.Log(ctx, from.Log, c, check)
	switch {
	case err != nil:
		return About{}, fmt.Errorf("move: check the log: %w", err)
	case head.Seq == 0:
		return About{}, ErrEmpty
	}
	about := About{Format: format, Customer: c, Events: head.Seq, Head: hex.EncodeToString(head.Hash[:]), ExportedAt: now.UTC().Truncate(time.Second)}
	line, err := json.Marshal(about)
	if err != nil {
		return About{}, fmt.Errorf("move: %w", err)
	}
	key, err := from.Keys.SealForMove(ctx, c, transfer, line)
	if err != nil {
		return About{}, fmt.Errorf("move: %w", err)
	}
	hasKey, err := from.Keys.HasKey(ctx, c)
	if err != nil {
		return About{}, fmt.Errorf("move: %w", err)
	}
	out := bufio.NewWriter(w)
	_, _ = fmt.Fprintf(out, "%s\n%s\n", line, base64.StdEncoding.EncodeToString(key)) // Flush returns its error
	for next := uint64(1); next <= head.Seq; {
		events, err := from.Log.Read(ctx, c, next, page)
		if err != nil {
			return About{}, fmt.Errorf("move: read the log: %w", err)
		}
		if len(events) == 0 {
			return About{}, fmt.Errorf("move: the log ends at %d, and had %d events", next-1, head.Seq)
		}
		for _, e := range events[:min(uint64(len(events)), head.Seq-next+1)] {
			if !hasKey && sealing.HasField(e) {
				return About{}, fmt.Errorf("move: event %d is sealed, and the key store here has no key of %q: use the broker's own keys folder: %w", e.Seq, c, sealing.ErrNoKey)
			}
			b := e.MarshalCanonical()
			_, _ = out.Write(binary.BigEndian.AppendUint32(nil, uint32(len(b)))) //nolint:gosec // far below 4 GiB
			_, _ = out.Write(b)
		}
		next += uint64(len(events))
	}
	if err := out.Flush(); err != nil {
		return About{}, fmt.Errorf("move: write the export: %w", err)
	}
	return about, nil
}

// Import reads what Export wrote from r into a broker where the customer has
// no log yet, and appends the event that says so. It reads all of r and
// checks it before it changes anything. An import that stopped halfway goes
// on where it was when it is repeated; one that is done already changes
// nothing.
func Import(ctx context.Context, to Broker, transfer *sealing.MasterKey, r io.ReadSeeker, now time.Time) (About, error) {
	about, err := readAll(r, nil)
	if err != nil {
		return About{}, err
	}
	c := about.Customer
	has, err := to.Log.Head(ctx, c)
	if err != nil {
		return About{}, fmt.Errorf("move: read the log here: %w", err)
	}
	if _, err := readAll(r, func(e eventlog.Event) error {
		if e.Seq == min(has.Seq, about.Events) {
			return same(ctx, to.Log, e)
		}
		return nil
	}); err != nil {
		return About{}, err
	}
	if err := to.Keys.TakeMoved(ctx, c, transfer, about.line, about.key); err != nil {
		return About{}, fmt.Errorf("move: %w", err)
	}
	if has.Seq > about.Events {
		return about, nil // it was imported before, and goes on here
	}
	var batch []eventlog.Event
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := to.Log.Append(ctx, eventlog.Anchor{Seq: batch[0].Seq - 1, Hash: batch[0].PrevHash}, batch); err != nil {
			return fmt.Errorf("move: append the log: %w", err)
		}
		batch = batch[:0]
		return nil
	}
	if _, err := readAll(r, func(e eventlog.Event) error {
		if e.Seq > has.Seq {
			batch = append(batch, e)
		}
		if len(batch) == page || e.Seq == about.Events {
			return flush()
		}
		return nil
	}); err != nil {
		return About{}, err
	}
	e, err := customer.NewImported(c, about.head, now)
	if err != nil {
		return About{}, fmt.Errorf("move: %w", err)
	}
	if err := to.Log.Append(ctx, about.head, []eventlog.Event{e.Seal(about.head)}); err != nil {
		return About{}, fmt.Errorf("move: append the log: %w", err)
	}
	return about, nil
}

// readAll reads r from its start, checks that its events are one unbroken
// chain that ends as its first line says, and calls each with every event
// whose chain holds so far, unless nil.
func readAll(r io.ReadSeeker, each func(eventlog.Event) error) (About, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return About{}, fmt.Errorf("move: read the export: %w", err)
	}
	in := bufio.NewReaderSize(r, maxLine)
	about, err := readAbout(in)
	if err != nil {
		return About{}, err
	}
	var at eventlog.Anchor
	for at.Seq < about.Events {
		e, err := readEvent(in)
		if err != nil {
			return About{}, err
		}
		if e.Customer != about.Customer {
			return About{}, fmt.Errorf("%w: event %d is not %q's", ErrFile, at.Seq+1, about.Customer)
		}
		if err := eventlog.VerifyChain(at, []eventlog.Event{e}); err != nil {
			return About{}, fmt.Errorf("%w: %w", ErrFile, err)
		}
		at = e.Anchor()
		if each != nil {
			if err := each(e); err != nil {
				return About{}, err
			}
		}
	}
	if _, err := in.ReadByte(); !errors.Is(err, io.EOF) {
		return About{}, fmt.Errorf("%w: something follows the last event", ErrFile)
	}
	if at != about.head {
		return About{}, fmt.Errorf("%w: the last event is not the one it names", ErrFile)
	}
	return about, nil
}

// readAbout reads the lines before the events.
func readAbout(in *bufio.Reader) (About, error) {
	bad := func(why string) (About, error) { return About{}, fmt.Errorf("%w: %s", ErrFile, why) }
	line, err := in.ReadSlice('\n')
	if err != nil {
		return bad("it has no first line")
	}
	var about About
	about.line = slices.Clone(line[:len(line)-1])
	if err := json.Unmarshal(about.line, &about); err != nil || about.Format != format || about.Customer == "" || about.Events == 0 {
		return bad("it does not start as " + format)
	}
	head, err := hex.DecodeString(about.Head)
	if err != nil || len(head) != len(about.head.Hash) {
		return bad("it names no last event")
	}
	about.head.Seq = about.Events
	copy(about.head.Hash[:], head)
	key, err := in.ReadSlice('\n')
	if err != nil {
		return bad("it has no key")
	}
	if about.key, err = base64.StdEncoding.DecodeString(string(key[:len(key)-1])); err != nil {
		return bad("its key is not base64")
	}
	return about, nil
}

func readEvent(in *bufio.Reader) (eventlog.Event, error) {
	var size [4]byte
	if _, err := io.ReadFull(in, size[:]); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: it ends early", ErrFile)
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > maxEvent {
		return eventlog.Event{}, fmt.Errorf("%w: an event of %d bytes", ErrFile, n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(in, b); err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: it ends early", ErrFile)
	}
	e, err := eventlog.UnmarshalCanonical(b)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("%w: %w", ErrFile, err)
	}
	return e, nil
}

// same reports, as an error, a log here that has another event in e's place.
func same(ctx context.Context, log eventlog.Store, e eventlog.Event) error {
	got, err := log.Read(ctx, e.Customer, e.Seq, 1)
	if err != nil {
		return fmt.Errorf("move: read the log here: %w", err)
	}
	if len(got) != 1 || got[0].Anchor() != e.Anchor() {
		return ErrNotEmpty
	}
	return nil
}
