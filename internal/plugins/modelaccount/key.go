package modelaccount

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

const (
	// keepStored is how long a key from a key/value store is used before it
	// is read again, so that one changed there is taken up.
	keepStored = 5 * time.Minute
	// keyMargin is how much longer than a call may take a key must hold for
	// the call to use it.
	keyMargin = 30 * time.Second
	// revokeTimeout bounds how long the end of a key holds up the call that
	// used it last.
	revokeTimeout = 5 * time.Second
)

// keySource gives an account's key, from OpenBao, and keeps it in memory for
// as long as it holds. A key that an engine made is ended there once it is
// replaced or refused and no call uses it any more.
type keySource struct {
	keys        *openbao.Keys
	path, field string

	reading sync.Mutex // held while a key is read, before mu
	mu      sync.Mutex
	next    *heldKey              // what the next call uses, if it holds long enough
	held    map[*heldKey]struct{} // next and those that calls still use
	closed  bool
}

// heldKey is a key and the calls that use it.
type heldKey struct {
	openbao.Key
	until time.Time // when it is no longer used
	calls int
}

// get returns a key for a call that begins at now and takes no longer than
// within, reading a new one when the last does not hold that long. The
// caller gives it back with done.
func (s *keySource) get(ctx context.Context, now time.Time, within time.Duration) (*heldKey, error) {
	s.reading.Lock()
	defer s.reading.Unlock()
	if k := s.use(now, within); k != nil {
		return k, nil
	}
	read, err := s.keys.Read(ctx, s.path, s.field)
	if err != nil {
		s.revoke(ctx, read)
		return nil, err
	}
	k := &heldKey{Key: read, until: now.Add(keepStored), calls: 1}
	if k.ID != "" {
		k.until = now.Add(k.Holds)
	}
	// One that ends sooner than the call may take serves the call it is read
	// for, and the next call reads another.
	last, ok := s.replace(k)
	if last != nil {
		s.revoke(ctx, last.Key)
	}
	if !ok {
		s.revoke(ctx, read)
		return nil, errors.New("the plugin is stopping")
	}
	return k, nil
}

// use returns the next key for one more call, or nil when it does not hold
// for the call.
func (s *keySource) use(now time.Time, within time.Duration) *heldKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.next
	if k == nil {
		return nil
	}
	end := now
	if k.ID != "" {
		end = now.Add(within + keyMargin)
	}
	if !end.Before(k.until) {
		return nil
	}
	k.calls++
	return k
}

// replace makes k the next key, and returns the one before when no call uses
// it, for the caller to end. ok is false once the source is closed.
func (s *keySource) replace(k *heldKey) (last *heldKey, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	last = s.retire()
	if s.held == nil {
		s.held = make(map[*heldKey]struct{})
	}
	s.next, s.held[k] = k, struct{}{}
	return last, true
}

// retire makes the next key one that no new call uses, and returns it when
// no call uses it now. The caller holds mu.
func (s *keySource) retire() *heldKey {
	k := s.next
	s.next = nil
	return s.unused(k)
}

// unused forgets k and returns it, when it is neither the next key nor used
// by a call. The caller holds mu.
func (s *keySource) unused(k *heldKey) *heldKey {
	if _, ok := s.held[k]; !ok || k == s.next || k.calls > 0 {
		return nil
	}
	delete(s.held, k)
	return k
}

// done gives k back at the end of its call. refused says that the provider
// refused it, so the next call reads another.
func (s *keySource) done(ctx context.Context, k *heldKey, refused bool) {
	s.mu.Lock()
	k.calls--
	var ends []*heldKey
	if refused && s.next != nil && s.next.Value == k.Value {
		ends = append(ends, s.retire())
	}
	ends = append(ends, s.unused(k))
	s.mu.Unlock()
	for _, e := range ends {
		if e != nil {
			s.revoke(ctx, e.Key)
		}
	}
}

// close ends every key that an engine made, also one that a call still uses,
// until ctx ends.
func (s *keySource) close(ctx context.Context) {
	s.mu.Lock()
	held := s.held
	s.next, s.held, s.closed = nil, nil, true
	s.mu.Unlock()
	for k := range held {
		_ = s.keys.Revoke(ctx, k.Key)
	}
}

// revoke ends k. One that OpenBao does not revoke now ends at its own time.
func (s *keySource) revoke(ctx context.Context, k openbao.Key) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	_ = s.keys.Revoke(ctx, k)
}
