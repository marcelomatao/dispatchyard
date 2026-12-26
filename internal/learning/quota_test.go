package learning

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The rate is what the reports of the last day used in an hour, over resets
// too, once they cover an hour. It follows a change of pace within a day.
func TestQuotaRates(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	clock, store := func() time.Time { return now }, memory.New()
	accounts, values, loop := resource.NewService(store, clock), learned.NewService(store, clock), NewQuota(store, clock)
	used, resets := 0.0, now.Add(5*time.Hour)
	// use reports for d, every 5 minutes, an account that uses an hour's
	// share of 100000 tokens, which reset every 5 hours.
	use := func(d time.Duration, anHour float64) {
		t.Helper()
		for end := now.Add(d); now.Before(end); {
			now = now.Add(5 * time.Minute)
			if !now.Before(resets) {
				used, resets = 0, resets.Add(5*time.Hour)
			}
			used += anHour / 12
			if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: "claude", Provider: "anthropic",
				Quotas: []resource.Quota{{Name: "tokens", Limit: 100000, Used: uint64(used), ResetsAt: resets}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	learn := func() (int, float64) {
		t.Helper()
		n, err := loop.Learn(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		r := lease.Rate{AnHour: -1}
		if err := values.Read(t.Context(), acme, func(v *learned.View) {
			l, _ := v.Of(lease.QuotaLoop, lease.RateOf("claude", "tokens")...)
			if now, ok := l.Now(); ok {
				if err := json.Unmarshal(now.Data, &r); err != nil {
					t.Error(err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		return n, r.AnHour
	}
	use(50*time.Minute, 12000)
	if n, _ := learn(); n != 0 {
		t.Error("a rate was learned from less than an hour")
	}
	use(23*time.Hour, 12000)
	if n, r := learn(); n != 1 || math.Abs(r-12000) > 600 {
		t.Errorf("learned %d, %.0f an hour; want 12000", n, r)
	}
	use(10*time.Minute, 12000)
	if n, _ := learn(); n != 0 {
		t.Error("the same rate was put again")
	}
	use(25*time.Hour, 1000)
	if n, r := learn(); n != 1 || math.Abs(r-1000) > 100 {
		t.Errorf("a day later: %d, %.0f an hour; want 1000", n, r)
	}
}

func TestUsageViewRestores(t *testing.T) {
	v := &usageView{Samples: map[string][]sample{"a\x00b": {{Used: 1, Limit: 2}}}}
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	again := &usageView{}
	if err := again.Restore(b); err != nil || len(again.Samples["a\x00b"]) != 1 {
		t.Errorf("restored %+v, %v", again, err)
	}
	if err := again.Restore([]byte("{")); err == nil {
		t.Error("restored what is no snapshot")
	}
}
