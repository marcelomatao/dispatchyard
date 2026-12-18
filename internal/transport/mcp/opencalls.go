package mcptransport

import "sync"

// openCalls counts the calls each agent has open, up to most.
type openCalls struct {
	most int

	mu   sync.Mutex
	open map[Caller]int
}

func newOpenCalls(most int) *openCalls {
	return &openCalls{most: most, open: make(map[Caller]int)}
}

// enter counts a call of c's as open and returns the function that ends
// it, or false when c has most open already.
func (o *openCalls) enter(c Caller) (release func(), ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.open[c] >= o.most {
		return nil, false
	}
	o.open[c]++
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.open[c]--; o.open[c] == 0 {
			delete(o.open, c)
		}
	}, true
}
