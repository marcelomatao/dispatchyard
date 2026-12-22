// Package leader keeps one broker of a cluster as the one that schedules.
// A broker leads while it holds a lease in the shared store, which it
// renews; when it stops renewing, even because it was only paused, the
// lease runs out and another broker takes it with the next term. Every
// write a leader makes as leader carries its term in a Fence, which the
// store checks in the same transaction, so a former leader's writes fail.
package leader

import (
	"context"
	"errors"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrFenced is returned for a write whose fence's term no longer leads.
var ErrFenced = errors.New("leader: this broker no longer leads; its write was refused")

// Fence names the lease a write is made under and the term it was held at.
type Fence struct {
	Name string
	Term uint64
}

// FencedAppender is a store that refuses an append whose fence no longer
// leads, with ErrFenced, in the same transaction as the append.
type FencedAppender interface {
	AppendFenced(ctx context.Context, after eventlog.Anchor, events []eventlog.Event, f Fence) error
}

// Fenced returns store with every append made under f. A store that is not
// a FencedAppender, such as local mode's, has one broker only, which
// always leads, so its appends go through as they are.
func Fenced(store eventlog.Store, f Fence) eventlog.Store {
	fa, ok := store.(FencedAppender)
	if !ok {
		return store
	}
	return fenced{Store: store, fa: fa, f: f}
}

type fenced struct {
	eventlog.Store
	fa FencedAppender
	f  Fence
}

func (s fenced) Append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	return s.fa.AppendFenced(ctx, after, events, s.f)
}
