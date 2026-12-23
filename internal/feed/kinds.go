// Package feed is what the broker sends of its log to those who follow it
// rather than read its views: agents through the MCP subscribe tool, and
// outside tools through the event stream. It names the kinds of events
// they may ask for, keeps the data of each event to the fields known to be
// safe to send (never sealed content), and follows one customer's log
// after a position. It knows no transport.
package feed

import (
	"fmt"
	"slices"
	"strings"
)

// The kinds of events a follower may ask for, each with the prefix of its
// events' types. No other event reaches a follower but through FollowAll,
// whose follower shows no event's data.
var kindPrefixes = []struct{ kind, prefix string }{
	{"agent", "dev.dispatchyard.agent."},
	{"blocker", "dev.dispatchyard.blocker."},
	{"answer", "dev.dispatchyard.answer."},
	{"lease", "dev.dispatchyard.lease."},
}

// Kinds returns the kinds a follower may ask for, in a fixed order.
func Kinds() []string {
	out := make([]string, len(kindPrefixes))
	for i, k := range kindPrefixes {
		out[i] = k.kind
	}
	return out
}

// KindOf returns the kind of events of type typ, or "" when it is of none.
func KindOf(typ string) string {
	for _, k := range kindPrefixes {
		if rest, ok := strings.CutPrefix(typ, k.prefix); ok && rest != "" {
			return k.kind
		}
	}
	return ""
}

// Refusal is a request the feed refuses for what it asked. Its message
// names the rule broken and is safe to show the caller.
type Refusal struct {
	msg string
}

// Error returns the refusal's message.
func (r *Refusal) Error() string { return r.msg }

func refusef(format string, args ...any) error {
	return &Refusal{msg: fmt.Sprintf(format, args...)}
}

// CheckKinds returns kinds checked to be one to four of the kinds Kinds
// names, without repeats, or a *Refusal.
func CheckKinds(kinds []string) ([]string, error) {
	if len(kinds) == 0 {
		return nil, refusef("no kinds: name at least one of agent, blocker, answer, lease")
	}
	if len(kinds) > len(kindPrefixes) {
		return nil, refusef("%d kinds: name at most %d", len(kinds), len(kindPrefixes))
	}
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		if prefixOf(k) == "" {
			// The kind is quoted, so the message stays one line of text.
			return nil, refusef("unknown kind %q: name agent, blocker, answer or lease", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// prefixOf returns the type prefix of kind, or "" for no kind.
func prefixOf(kind string) string {
	for _, k := range kindPrefixes {
		if k.kind == kind {
			return k.prefix
		}
	}
	return ""
}
