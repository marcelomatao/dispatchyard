package lease

import (
	"cmp"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Limits are how many leases one agent and one customer may have at once.
// In Policy.Customers a zero is the policy's own limit.
type Limits struct {
	// PerAgent and PerCustomer are of the leases that hold room.
	PerAgent, PerCustomer int
	// QueuedPerAgent and QueuedPerCustomer are of those that wait.
	QueuedPerAgent, QueuedPerCustomer int
}

// limits are customer c's: its own, and the policy's where it has none.
func (p Policy) limits(c eventlog.CustomerID) Limits {
	own := p.Customers[c]
	return Limits{
		PerAgent: cmp.Or(own.PerAgent, p.PerAgent), PerCustomer: cmp.Or(own.PerCustomer, p.PerCustomer),
		QueuedPerAgent:    cmp.Or(own.QueuedPerAgent, p.QueuedPerAgent),
		QueuedPerCustomer: cmp.Or(own.QueuedPerCustomer, p.QueuedPerCustomer),
	}
}

func (l Limits) check() error {
	if l.PerAgent < 1 || l.PerCustomer < l.PerAgent {
		return fmt.Errorf("lease: %d leases per agent and %d per customer; want 1 or more, and no fewer per customer",
			l.PerAgent, l.PerCustomer)
	}
	if l.QueuedPerAgent < 1 || l.QueuedPerCustomer < l.QueuedPerAgent {
		return fmt.Errorf("lease: %d queued leases per agent and %d per customer; want 1 or more, and no fewer "+
			"per customer", l.QueuedPerAgent, l.QueuedPerCustomer)
	}
	return nil
}
