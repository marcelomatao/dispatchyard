package modelaccount

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"sync"
	"time"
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

// maxQuotaName is the longest name of a quota that the broker takes.
const maxQuotaName = 63

// ofModel returns qs, the quotas of one model, each with the model's name
// before its own. One too long for that is cut, and ends in a part of its
// hash, so that two models never share a quota.
func ofModel(model string, qs []quota) []quota {
	for i, q := range qs {
		m := model
		if most := maxQuotaName - len(" "+q.name); len(m) > most {
			sum := sha256.Sum256([]byte(m))
			end := "~" + hex.EncodeToString(sum[:4])
			m = m[:most-len(end)] + end
		}
		qs[i].name = m + " " + q.name
	}
	return qs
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
