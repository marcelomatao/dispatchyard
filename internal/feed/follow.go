package feed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Limits bound one call of Follow.
type Limits struct {
	// Page is how many events one read of the log returns at most.
	Page int
	// MaxEvents is how many events one call sends at most, and MaxScan how
	// many it reads, sent or not.
	MaxEvents, MaxScan int
	// Wait is how long a call that has caught up waits for a new event.
	Wait time.Duration
}

// Start returns the position to follow customer's log after: after, or
// the customer's head when after is nil. A position past the head is
// refused with a *Refusal.
func Start(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, after *uint64) (uint64, error) {
	head, err := log.Head(ctx, customer)
	if err != nil {
		return 0, fmt.Errorf("feed: head of %s: %w", customer, err)
	}
	if after == nil {
		return head.Seq, nil
	}
	if *after > head.Seq {
		return 0, refusef("position %d is past the end of this customer's log, at %d", *after, head.Seq)
	}
	return *after, nil
}

// Send receives one event of the kind it is of.
type Send func(ctx context.Context, kind string, e eventlog.Event) error

// Follow sends to send, in order, the events of customer's log of kinds
// (as CheckKinds returns them) after position pos, and returns the
// position up to which it read: the one to follow on after. It returns
// once it has sent what was there, or after waiting up to lim.Wait for a
// new event, or at its limits of events sent or read. Every read names
// customer, so the store itself keeps it to that customer's log; an event
// the store answers that is not the next of that log stops it with an
// error, unsent. Any error is the store's, send's, or ctx's.
func Follow(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, pos uint64, kinds []string,
	lim Limits, send Send,
) (uint64, error) {
	wants := func(kind string) bool { return slices.Contains(kinds, kind) }
	return followMatching(ctx, log, customer, pos, wants, lim, send)
}

// FollowAll is Follow for every event of customer's log, whatever its
// kind; an event of none is sent with the kind "". It is for a follower
// that shows no event's data, such as the board's timeline, which shows
// every event by its clear fields: Data keeps to the kinds' events.
func FollowAll(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, pos uint64,
	lim Limits, send Send,
) (uint64, error) {
	return followMatching(ctx, log, customer, pos, func(string) bool { return true }, lim, send)
}

// followMatching is Follow for the events whose kind wants.
func followMatching(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, pos uint64,
	wants func(kind string) bool, lim Limits, send Send,
) (uint64, error) {
	waitCtx, cancel := context.WithTimeout(ctx, lim.Wait)
	defer cancel()
	sent, read := 0, 0
	for {
		events, err := log.Read(ctx, customer, pos+1, lim.Page)
		if err != nil {
			return pos, fmt.Errorf("feed: read %s after %d: %w", customer, pos, err)
		}
		for _, e := range events {
			if e.Customer != customer || e.Seq != pos+1 {
				return pos, fmt.Errorf("feed: the store answered a read of %s after %d with seq %d of %s",
					customer, pos, e.Seq, e.Customer)
			}
			pos, read = e.Seq, read+1
			if kind := KindOf(e.Type); wants(kind) {
				if err := send(ctx, kind, e); err != nil {
					return pos, err
				}
				sent++
			}
			if sent >= lim.MaxEvents || read >= lim.MaxScan {
				return pos, nil
			}
		}
		if len(events) == lim.Page {
			continue
		}
		if sent > 0 {
			return pos, nil
		}
		switch err := log.Wait(waitCtx, customer, pos); {
		case ctx.Err() != nil:
			return pos, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return pos, nil
		case err != nil:
			return pos, fmt.Errorf("feed: wait on %s after %d: %w", customer, pos, err)
		}
	}
}
