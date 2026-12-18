package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Limits on the key sets the broker keeps.
const (
	// maxKeys bounds the keys kept from one key set.
	maxKeys = 64
	// minRefresh is the least time between two fetches of one server's key
	// set, so tokens with unknown key ids cannot make the broker fetch on
	// every request.
	minRefresh = 30 * time.Second
	// maxKeyAge is how long a key set is used before it is fetched again.
	maxKeyAge = time.Hour
)

// errUnknownKey is returned for a key id that is not in the key set.
var errUnknownKey = errors.New("agent: no signing key with that key id")

// issuerKeys holds the public signing keys of one authorization server,
// found from its metadata (RFC 8414 or OpenID Connect Discovery) and fetched
// from its jwks_uri. It fetches again when a key id is unknown or the set is
// older than maxKeyAge, but never twice within minRefresh. It starts no
// goroutine: a fetch runs in the caller's, under the caller's context.
type issuerKeys struct {
	issuer string
	client *http.Client
	now    func() time.Time

	fetching sync.Mutex // held for a whole fetch, so callers share one

	mu        sync.RWMutex
	jwksURI   string
	keys      map[string]jose.JSONWebKey
	fetchedAt time.Time
	triedAt   time.Time
}

func newIssuerKeys(issuer string, client *http.Client, now func() time.Time) *issuerKeys {
	return &issuerKeys{issuer: issuer, client: client, now: now}
}

// key returns the public key with the key id kid.
func (k *issuerKeys) key(ctx context.Context, kid string) (jose.JSONWebKey, error) {
	if key, ok, fresh := k.lookup(kid); ok && fresh {
		return key, nil
	}
	k.fetching.Lock()
	defer k.fetching.Unlock()
	// Another caller may have fetched while this one waited.
	key, ok, fresh := k.lookup(kid)
	if ok && fresh {
		return key, nil
	}
	k.mu.RLock()
	tried := k.triedAt
	k.mu.RUnlock()
	if !tried.IsZero() && k.now().Sub(tried) < minRefresh {
		if ok {
			return key, nil
		}
		return jose.JSONWebKey{}, errUnknownKey
	}
	if err := k.fetch(ctx); err != nil {
		if ok {
			// The server is out of reach: keep using what it last served.
			return key, nil
		}
		return jose.JSONWebKey{}, err
	}
	if key, ok, _ = k.lookup(kid); ok {
		return key, nil
	}
	return jose.JSONWebKey{}, errUnknownKey
}

// lookup returns the key with key id kid, whether there is one, and
// whether the set it came from is fresh.
func (k *issuerKeys) lookup(kid string) (key jose.JSONWebKey, ok, fresh bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	key, ok = k.keys[kid]
	return key, ok, !k.fetchedAt.IsZero() && k.now().Sub(k.fetchedAt) < maxKeyAge
}

// fetch finds the jwks_uri if it is not known yet, then fetches the key set
// and replaces the one held. Only one fetch runs at a time.
func (k *issuerKeys) fetch(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	k.mu.Lock()
	k.triedAt = k.now()
	uri := k.jwksURI
	k.mu.Unlock()
	if uri == "" {
		var err error
		if uri, err = discover(ctx, k.client, k.issuer); err != nil {
			return err
		}
	}
	keys, err := k.fetchKeySet(ctx, uri)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.jwksURI, k.keys, k.fetchedAt = uri, keys, k.now()
	return nil
}

// fetchKeySet fetches the key set at uri and returns its usable keys by key
// id: public signing keys that are not symmetric and have a key id. A key
// go-jose cannot read is skipped, not fatal, so one new key type does not
// lock every agent out.
func (k *issuerKeys) fetchKeySet(ctx context.Context, uri string) (map[string]jose.JSONWebKey, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := getJSON(ctx, k.client, uri, &set); err != nil {
		return nil, fmt.Errorf("agent: fetch the keys of %s: %w", k.issuer, err)
	}
	keys := make(map[string]jose.JSONWebKey)
	for _, raw := range set.Keys {
		var key jose.JSONWebKey
		if err := json.Unmarshal(raw, &key); err != nil {
			continue
		}
		if key.KeyID == "" || !key.Valid() || !key.IsPublic() || (key.Use != "" && key.Use != "sig") {
			continue
		}
		if _, sym := key.Key.([]byte); sym {
			continue
		}
		if _, dup := keys[key.KeyID]; dup || len(keys) == maxKeys {
			continue
		}
		keys[key.KeyID] = key
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("agent: the key set of %s has no usable signing key", k.issuer)
	}
	return keys, nil
}
