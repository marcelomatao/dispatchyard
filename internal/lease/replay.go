package lease

import (
	"encoding/json"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Would is what admission would answer for a lease that waits, under the
// view's policy and with what was learned so far.
type Would struct {
	// Machine or Account is where it would be granted, and Model the model
	// it would be given; all are empty when it would wait.
	Machine, Account, Model string
	// Size is the room its step would be given, wherever it ran.
	Size Room
	// Held says that it would be held back for quota to spare.
	Held bool
}

// Would returns what admission would answer for lease id at now, and false
// for a lease that does not wait. It is for replaying a log: it grants
// nothing.
func (v *View) Would(id string, now time.Time) (Would, bool) {
	l, ok := v.leases[id]
	if !ok || l.State != Requested && l.State != Queued {
		return Would{}, false
	}
	d := v.admit(*l, now)
	return Would{Machine: d.machine, Account: d.account, Model: d.model, Size: v.size(*l), Held: d.reason == reasonWaits}, true
}

// Forecast is the share of account's quota q that is forecast at now to go
// unused when it resets, from what was learned, and false when its use was
// never learned.
func (v *View) Forecast(account string, q resource.Quota, now time.Time) (float64, bool) {
	known, _ := v.learned.Of(QuotaLoop, RateOf(account, q.Name)...)
	last, ok := known.Now()
	var r Rate
	if !ok || q.Limit == 0 || json.Unmarshal(last.Data, &r) != nil {
		return 0, false
	}
	return forecastSpare(q, r, now), true
}

// OverUsual reports whether change would be marked as far above what is
// usual for lease id's class.
func (v *View) OverUsual(id string, change Change) bool {
	l, ok := v.leases[id]
	return ok && v.overUsual(*l, change) > 0
}
