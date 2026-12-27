package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// finishEvery is how often a server looks for removals of texts that the
// logs record and that were not done.
const finishEvery = time.Minute

// startEraser finishes the removals of texts that the logs of customers
// record, at once and then every finishEvery or at each of ticks, unless
// nil, until ctx ends or stop is called; stop waits for it to end. It lists
// customers anew each time, so a customer with no registered agent, or
// created since, is among them. Without a Store or keys that can be
// destroyed it does nothing.
func (a AgentSessions) startEraser(ctx context.Context, customers grpctransport.Customers, ticks <-chan time.Time, log *slog.Logger) (stop func()) {
	keys, ok := a.Keys.(erase.Keys)
	if !ok || a.Store == nil {
		return func() {}
	}
	erased, stopTicker := erase.NewService(a.Store, keys, a.Clock), func() {}
	if ticks == nil {
		t := time.NewTicker(finishEvery)
		ticks, stopTicker = t.C, t.Stop
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopTicker()
		for {
			finishRemovals(ctx, erased, customers, log)
			select {
			case <-ctx.Done():
				return
			case <-ticks:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// finishRemovals goes once over every customer; what fails is logged, and
// tried again the next time.
func finishRemovals(ctx context.Context, erased *erase.Service, customers grpctransport.Customers, log *slog.Logger) {
	list, err := customers.List(ctx)
	if err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "erase: list the customers", "err", err)
	}
	for _, c := range customerIDs(list) {
		if err := erased.Finish(ctx, c); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "erase: finish the removals in the log", "customer", string(c), "err", err)
		}
	}
}

func customerIDs(list []customer.Customer) []eventlog.CustomerID {
	ids := make([]eventlog.CustomerID, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	return ids
}
