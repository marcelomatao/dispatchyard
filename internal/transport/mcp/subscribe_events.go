package mcptransport

import (
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/feed"
)

// kindOf returns the kind of events of type typ, as the subscribe tool's
// schema names it, or "" when it is of none (see package feed).
func kindOf(typ string) string { return feed.KindOf(typ) }

// delivered is one event as a subscriber receives it: the envelope, and
// the data fields known to be safe to send to every agent of the event's
// customer (feed.Data). Position is the event's place in its customer's
// log, the position to resume after.
type delivered struct {
	SubscriptionID string `json:"subscription_id"`
	Position       uint64 `json:"position"`
	Kind           string `json:"kind"`
	Type           string `json:"type"`
	ID             string `json:"id"`
	Subject        string `json:"subject,omitempty"`
	Time           string `json:"time"`
	Actor          string `json:"actor"`
	Data           any    `json:"data,omitempty"`
}

// deliveredOf returns e as subscription sub delivers it, as an event of
// kind.
func deliveredOf(sub, kind string, e eventlog.Event) delivered {
	return delivered{
		SubscriptionID: sub, Position: e.Seq, Kind: kind, Type: e.Type, ID: e.ID,
		Subject: e.Subject, Time: timestamp(e.Time), Actor: e.Actor, Data: feed.Data(e),
	}
}
