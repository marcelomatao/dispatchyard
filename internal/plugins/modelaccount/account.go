package modelaccount

import (
	"context"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

// account is one model account: how to call it, its key and its quotas as
// last known.
type account struct {
	customer, name, provider string

	api    provider
	base   *url.URL
	models []string
	agents bool // whether agents' model calls may use it too
	key    keySource

	mu      sync.Mutex
	quotas  map[string]quota
	noLimit bool // its provider said that it has none
}

// quota is one limit of an account as its provider last gave it.
type quota struct {
	name        string
	limit, used uint64
	resetsAt    time.Time
}

// learn keeps what the provider said of the quotas in qs, and leaves the
// others as they were.
func (a *account) learn(qs []quota) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.quotas == nil {
		a.quotas = make(map[string]quota)
	}
	for _, q := range qs {
		if q.name != "" && q.limit > 0 && !q.resetsAt.IsZero() {
			a.quotas[q.name] = q
		}
	}
}

// replace keeps qs, all the quotas the provider says there are, in place of
// those known: none is no limit.
func (a *account) replace(qs []quota) {
	a.mu.Lock()
	a.quotas, a.noLimit = nil, len(qs) == 0
	a.mu.Unlock()
	a.learn(qs)
}

// known returns the quotas as last known at now, by name, or that there is
// no limit. One that has reset since is all there again.
func (a *account) known(now time.Time) (_ []quota, noLimit bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]quota, 0, len(a.quotas))
	for _, q := range a.quotas {
		if !now.Before(q.resetsAt) {
			q.used = 0
		}
		out = append(out, q)
	}
	slices.SortFunc(out, func(x, y quota) int {
		if x.name < y.name {
			return -1
		}
		return 1
	})
	return out, a.noLimit
}

const (
	// keepStored is how long a key from a key/value store is used before it
	// is read again, so that one changed there is taken up.
	keepStored = 5 * time.Minute
	// keyMargin is how long before its end a key is no longer used: longer
	// than a call takes.
	keyMargin = callTimeout + 30*time.Second
)

// keySource gives an account's key, from OpenBao, and keeps it in memory for
// as long as it holds.
type keySource struct {
	keys        *openbao.Keys
	path, field string

	mu    sync.Mutex
	key   openbao.Key
	until time.Time
}

// get returns the key at now, reading a new one when the last no longer
// holds.
func (s *keySource) get(ctx context.Context, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key.Value != "" && now.Before(s.until) {
		return s.key.Value, nil
	}
	s.drop(ctx)
	k, err := s.keys.Read(ctx, s.path, s.field)
	if err != nil {
		_ = s.keys.Revoke(context.WithoutCancel(ctx), k)
		return "", err
	}
	s.key, s.until = k, now.Add(keepStored)
	if k.ID != "" {
		// One that ends sooner than that serves the call it is read for.
		s.until = now.Add(k.Holds - keyMargin)
	}
	return k.Value, nil
}

// refused forgets value, a key the provider refused, so the next call reads
// another.
func (s *keySource) refused(ctx context.Context, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key.Value == value {
		s.drop(ctx)
	}
}

// close ends the key, when its engine made it.
func (s *keySource) close(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop(ctx)
}

// drop ends and forgets the key. One that OpenBao does not revoke now ends
// at its own time.
func (s *keySource) drop(ctx context.Context) {
	if s.key.Value != "" {
		_ = s.keys.Revoke(context.WithoutCancel(ctx), s.key)
	}
	s.key, s.until = openbao.Key{}, time.Time{}
}
