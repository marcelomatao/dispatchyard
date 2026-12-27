package rules

import "github.com/marcelomatao/dispatchyard/internal/eventlog"

// Holds returns how many answers p holds of customer c's.
func (p *Proposer) Holds(c eventlog.CustomerID) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.seen[c]; h != nil {
		for _, r := range h.runs {
			n += len(r.blockers)
		}
	}
	return n
}
