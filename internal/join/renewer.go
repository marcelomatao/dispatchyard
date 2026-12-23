package join

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// ErrExpired is KeepRenewed's error once the machine's certificate expired
// before it could renew it: it must join again, with a new code.
var ErrExpired = errors.New("join: the machine's certificate expired before it renewed; join again with a new code")

// retryAfter is how long KeepRenewed waits after a failed renewal.
const retryAfter = time.Minute

// RenewOptions configure KeepRenewed.
type RenewOptions struct {
	// Clock says when it is; nil means time.Now. After waits; nil means
	// time.After.
	Clock func() time.Time
	After func(time.Duration) <-chan time.Time
	// Renewed, when set, is called with each identity saved.
	Renewed func(*Identity)
	// Logger receives failed renewals. Nil discards them.
	Logger *slog.Logger
}

// KeepRenewed renews the machine's identity in dir through c once two
// thirds of its certificate's life have passed, saving each new one, until
// ctx is done, and then returns nil. A failed renewal is tried again a
// minute later while the certificate lasts; once it has expired,
// KeepRenewed returns ErrExpired.
func KeepRenewed(ctx context.Context, c *Client, dir string, opts RenewOptions) error {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.After == nil {
		opts.After = time.After
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	id, err := LoadIdentity(dir)
	if err != nil {
		return err
	}
	for {
		life := id.Cert.NotAfter.Sub(id.Cert.NotBefore)
		wait := id.Cert.NotBefore.Add(life * 2 / 3).Sub(opts.Clock())
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-opts.After(max(wait, 0)):
			}
			if !opts.Clock().Before(id.Cert.NotAfter) {
				return ErrExpired
			}
			next, err := c.Renew(ctx, id)
			if err == nil {
				err = SaveIdentity(dir, next)
			}
			if err == nil {
				id = next
				break
			}
			if ctx.Err() != nil {
				return nil
			}
			opts.Logger.WarnContext(ctx, "renew the machine's certificate", "err", err, "expires", id.Cert.NotAfter)
			wait = min(retryAfter, id.Cert.NotAfter.Sub(opts.Clock()))
		}
		if opts.Renewed != nil {
			opts.Renewed(id)
		}
	}
}
