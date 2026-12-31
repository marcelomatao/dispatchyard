package lease

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// QuotaLoop is the name of the learning loop whose values are how fast an
// account's quota is used: each a Rate, about the account and the quota.
const QuotaLoop = "quota"

// RateOf is what the learned rate of an account's quota is about.
func RateOf(account, quota string) []string { return []string{account, quota} }

// Rate is how much of a quota is used in an hour.
type Rate struct {
	AnHour float64 `json:"an_hour"`
}

const (
	// CanWaitFor is the longest a step marked as able to wait is held back.
	CanWaitFor = 24 * time.Hour
	// spareEnough is the share of a quota that must be forecast to go
	// unused for a step that can wait to use it.
	spareEnough = 0.05
)

const reasonWaits = "held back for quota that would otherwise go unused; its owner marked it as able to wait"

// mayHold reports whether s is one that p holds back for quota that would go
// unused: a model call whose owner marked it. No other step ever is.
func (p Policy) mayHold(s Step) bool {
	return p.LearnedQuota && s.CanWait && s.Kind == "model_call"
}

// waits reports whether l may be held back at now: its policy holds such
// steps back, and it has not waited CanWaitFor yet.
func (v *View) waits(l Lease, now time.Time) bool {
	return v.policy.mayHold(l.Step) && !now.IsZero() && (l.RequestedAt.IsZero() || now.Sub(l.RequestedAt) < CanWaitFor)
}

// toSpare returns the accounts, of those that use allows, that a step that
// can wait may go to, each with the share of its scarcest quota that is
// forecast to go unused before it resets. It is empty when the step waits,
// and nil when some account of them with quota left has a quota whose use was
// never learned: then nothing is known to wait for. An account takes one such
// step for each report it makes of its quotas, since a report cannot hold the
// use of a step that went after it.
func (v *View) toSpare(use func(account string) bool, now time.Time) map[string]float64 {
	spare, went := map[string]float64{}, v.lastHeldBack()
	for _, a := range v.resources.Accounts() {
		if a.BrokerOnly || !use(a.Name) {
			continue
		}
		left := math.Inf(1)
		for _, q := range a.Quotas {
			if !now.Before(q.ResetsAt) {
				continue // it has reset, so it is all there
			}
			if q.Room() == 0 {
				left = 0
				break
			}
			known, _ := v.learned.Of(QuotaLoop, RateOf(a.Name, q.Name)...)
			last, ok := known.Now()
			var r Rate
			if !ok || json.Unmarshal(last.Data, &r) != nil {
				return nil
			}
			left = min(left, forecastSpare(q, r, now))
		}
		if at, ok := went[a.Name]; ok && len(a.Quotas) > 0 && !at.Before(a.ReportedAt) {
			continue
		}
		if left > spareEnough {
			spare[a.Name] = left
		}
	}
	return spare
}

// mostSpare is the account of spare with the most to spare, the first by
// name among equals.
func mostSpare(spare map[string]float64) string {
	best, most := "", 0.0
	for _, name := range slices.Sorted(maps.Keys(spare)) {
		if spare[name] > most {
			best, most = name, spare[name]
		}
	}
	return best
}

// lastHeldBack is when each account was last granted to a call that the
// policy may hold back.
func (v *View) lastHeldBack() map[string]time.Time {
	at := map[string]time.Time{}
	for _, l := range v.leases {
		if l.Account != "" && v.policy.mayHold(l.Step) && l.GrantedAt.After(at[l.Account]) {
			at[l.Account] = l.GrantedAt
		}
	}
	return at
}

// forecastSpare is the share of q that will be left when it resets, if its
// use goes on at r.
func forecastSpare(q resource.Quota, r Rate, now time.Time) float64 {
	return (float64(q.Room()) - r.AnHour*q.ResetsAt.Sub(now).Hours()) / float64(q.Limit)
}
