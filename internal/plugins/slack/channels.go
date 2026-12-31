package slack

import (
	"errors"
	"fmt"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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
		customerID, id, named := strings.Cut(pair, "=")
		if !named {
			customerID, id = "", pair
		}
		customerID, id = strings.TrimSpace(customerID), strings.TrimSpace(id)
		if named && customerID != "" && !customer.ValidID(eventlog.CustomerID(customerID)) {
			return nil, fmt.Errorf("slack: channel names %q, which is not a customer's id: 1 to 63 lower-case "+
				"letters, digits and hyphens, starting with a letter and not ending with a hyphen", customerID)
		}
		if _, twice := out[customerID]; twice || named && customerID == "" || !channelPattern.MatchString(id) {
			return nil, errChannel
		}
		out[customerID] = id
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
