package lease

import (
	"encoding/json"
	"math"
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

// admitWaiting picks for a step that can wait the account with the largest
// share of its scarcest quota forecast to go unused before it resets, or
// says that it waits. forecast is false when some account with quota left
// has a quota whose use was never learned: then nothing is known to wait
// for.
func (v *View) admitWaiting(now time.Time) (d decision, forecast bool) {
	best, most := "", spareEnough
	for _, a := range v.resources.Accounts() {
		spare := math.Inf(1)
		for _, q := range a.Quotas {
			if !now.Before(q.ResetsAt) {
				continue // it has reset, so it is all there
			}
			if q.Room() == 0 {
				spare = 0
				break
			}
			known, _ := v.learned.Of(QuotaLoop, RateOf(a.Name, q.Name)...)
			last, ok := known.Now()
			var r Rate
			if !ok || json.Unmarshal(last.Data, &r) != nil {
				return decision{}, false
			}
			spare = min(spare, forecastSpare(q, r, now))
		}
		if spare > most {
			best, most = a.Name, spare
		}
	}
	if best == "" {
		return decision{reason: reasonWaits}, true
	}
	return decision{account: best}, true
}

// forecastSpare is the share of q that will be left when it resets, if its
// use goes on at r.
func forecastSpare(q resource.Quota, r Rate, now time.Time) float64 {
	return (float64(q.Room()) - r.AnHour*q.ResetsAt.Sub(now).Hours()) / float64(q.Limit)
}
