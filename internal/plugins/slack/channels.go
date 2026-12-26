package slack

import (
	"errors"
	"strings"
)

// errChannel says how the grant channel is written.
var errChannel = errors.New("slack: channel is neither a channel's id, such as C0123ABCD, nor customer=id pairs " +
	"by commas, each customer once, with at most one id alone for every other customer")

// channels is where each customer's blockers are posted, by the customer's
// id, with the channel of every customer not named under "".
type channels map[string]string

// parseChannels reads the grant channel: one channel's id for every
// customer, or "acme=C0123ABCD, globex=C0456EFGH", where an id alone among
// the pairs is the channel of the customers not named. With none, theirs are
// not posted at all: they must not land in another customer's channel.
func parseChannels(v string) (channels, error) {
	out := channels{}
	for pair := range strings.SplitSeq(v, ",") {
		pair = strings.TrimSpace(pair)
		customer, id, named := strings.Cut(pair, "=")
		if !named {
			customer, id = "", pair
		}
		customer, id = strings.TrimSpace(customer), strings.TrimSpace(id)
		if _, twice := out[customer]; twice || named && customer == "" || !channelPattern.MatchString(id) {
			return nil, errChannel
		}
		out[customer] = id
	}
	return out, nil
}

// of is customer's channel, false where it has none.
func (c channels) of(customer string) (string, bool) {
	id, ok := c[customer]
	if !ok {
		id, ok = c[""]
	}
	return id, ok
}
