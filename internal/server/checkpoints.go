package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// The checkpoint policy of a server that names none: a checkpoint once a
// log is a thousand events on, or five minutes after the last one if it
// moved on at all. A server looks every ten seconds.
const (
	defaultCheckpointEvery    = 1000
	defaultCheckpointInterval = 5 * time.Minute
	checkpointLookEvery       = 10 * time.Second
)

// Checkpoints configures the signed checkpoints a server takes of every
// customer's log, and of the registry's log of the customers created, so
// that a log rewritten and resealed behind the broker's back no longer
// verifies.
type Checkpoints struct {
	// Signer signs them. Nil takes none, which the server warns of at start.
	Signer *checkpoint.Signer
	// Store keeps them. It is required with a Signer.
	Store checkpoint.Store
	// Copy, when set, is the locked bucket every checkpoint is copied to
	// after it is taken, so that whoever can change the log and the store
	// cannot change every copy.
	Copy *checkpoint.LockedCopy
	// Policy says when a log's checkpoint is due. The zero Policy means a
	// checkpoint every thousand events or five minutes.
	Policy checkpoint.Policy
	// Ticks, when set, says when to look for due checkpoints, in place of a
	// ticker every ten seconds. Tests drive the checkpoints with it.
	Ticks <-chan time.Time
}

// checkpointDeps are what the checkpoints need of the server.
type checkpointDeps struct {
	log       eventlog.Store
	clock     func() time.Time
	customers grpctransport.Customers
	// metrics counts the checkpoints; nil counts none.
	metrics *observe.Checkpoints
	logger  *slog.Logger
}

// check reports a configuration start would refuse.
func (c Checkpoints) check() error {
	if c.Signer != nil && c.Store == nil {
		return errors.New("server: a checkpoint key with no checkpoint store")
	}
	return nil
}

// start takes the checkpoints of the logs in d.log until stop is called;
// stop ends it, then takes a final checkpoint of each log that moved on
// and returns. Call stop only once nothing more is appended to the log,
// so the final checkpoints cover every event. With no Signer or no log it
// runs nothing. Errors taking a checkpoint are logged and counted, and
// never stop the server.
func (c Checkpoints) start(ctx context.Context, d checkpointDeps) (stop func(), _ error) {
	log := d.logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if d.log == nil || d.customers == nil {
		return func() {}, nil
	}
	if c.Signer == nil {
		log.WarnContext(ctx, "no checkpoint key: the log is not checkpointed, so a log "+
			"rewritten and resealed from its start still verifies")
		return func() {}, nil
	}
	if c.Store == nil {
		return nil, errors.New("server: a checkpoint key with no checkpoint store")
	}
	policy := c.Policy
	if policy == (checkpoint.Policy{}) {
		policy = checkpoint.Policy{Every: defaultCheckpointEvery, Interval: defaultCheckpointInterval}
	}
	clock := d.clock
	if clock == nil {
		clock = time.Now
	}
	cp, err := checkpoint.NewCheckpointer(d.log, c.Store, c.Signer, policy, clock)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	opts := checkpoint.RunnerOptions{
		Customers: checkpointedLogs(d.customers), Logger: log,
		Taken: d.metrics.Taken, Failed: d.metrics.Failed,
	}
	if c.Copy != nil {
		opts.Copy = func(ctx context.Context, customer eventlog.CustomerID) error {
			_, err := c.Copy.Sync(ctx, c.Store, customer)
			return err
		}
	}
	runner, err := checkpoint.NewRunner(cp, opts)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	ticks, stopTicker := c.Ticks, func() {}
	if ticks == nil {
		t := time.NewTicker(checkpointLookEvery)
		ticks, stopTicker = t.C, t.Stop
	}
	// Not ctx: the server stops the runner itself once its listeners are
	// closed, which is after ctx ends.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(runCtx, ticks)
	}()
	log.InfoContext(ctx, "checkpoints of the log are signed with the broker's key",
		"key_id", c.Signer.KeyID(), "every_events", policy.Every, "interval", policy.Interval.String())
	return func() {
		cancel()
		<-done
		stopTicker()
	}, nil
}

// checkpointedLogs lists the logs to checkpoint: the registry's, then each
// customer's.
func checkpointedLogs(customers grpctransport.Customers) func(context.Context) ([]eventlog.CustomerID, error) {
	return func(ctx context.Context) ([]eventlog.CustomerID, error) {
		list, err := customers.List(ctx)
		if err != nil {
			return nil, err
		}
		logs := make([]eventlog.CustomerID, 0, len(list)+1)
		logs = append(logs, customer.Registry)
		for _, c := range list {
			logs = append(logs, c.ID)
		}
		return logs, nil
	}
}
