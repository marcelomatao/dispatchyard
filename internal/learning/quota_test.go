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

// An account that is not used reports nothing: that time lowers its rate, to
// 0 after a day, however long ago its last report is.
func TestTimeWithoutAReportIsTimeWithoutUse(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	clock, store := func() time.Time { return now }, memory.New()
	accounts, values, loop := resource.NewService(store, clock), learned.NewService(store, clock), NewQuota(store, clock)
	report := func(used, limit uint64) {
		t.Helper()
		if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: "claude", Provider: "anthropic",
			Quotas: []resource.Quota{{Name: "tokens", Limit: limit, Used: used, ResetsAt: now.Add(7 * 24 * time.Hour)}}}); err != nil {
			t.Fatal(err)
		}
	}
	rate := func(when string, want float64) {
		t.Helper()
		if _, err := loop.Learn(t.Context(), acme); err != nil {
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
		if math.Abs(r.AnHour-want) > 1 {
			t.Errorf("%s: %.0f an hour, want %.0f", when, r.AnHour, want)
		}
	}
	for i := range uint64(MinRuns + 1) {
		report(i*60, 1900)
		now = now.Add(time.Minute)
	}
	rate("after eleven minutes", -1)
	now = now.Add(49 * time.Minute)
	rate("600 used, all in the first of an hour", 600)
	now = now.Add(5 * time.Hour)
	rate("600 used in six hours", 100)
	now = now.Add(18*time.Hour + 10*time.Minute)
	rate("nothing used for a day", 0)
	now = now.Add(72 * time.Hour)
	report(1080, 1900)
	rate("the first use in three days", 20)
	now = now.Add(23 * time.Hour)
	report(1080, 1000000)
	rate("one use in the last day", 20)
	now = now.Add(24 * time.Hour)
	rate("nothing used for a day again, though the limit is far larger", 0)
}

// An account that is gone leaves no reports behind, so one of its name that
// comes later starts anew.
func TestAnAccountThatIsGoneIsForgotten(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	clock, store := func() time.Time { return now }, memory.New()
	accounts, loop := resource.NewService(store, clock), NewQuota(store, clock)
	left := func() (n int) {
		t.Helper()
		if err := loop.ReadLog(t.Context(), acme); err != nil {
			t.Fatal(err)
		}
		if err := loop.usage.Read(t.Context(), acme, func(v *usageView) error { n = len(v.Samples); return nil }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	report := func(a resource.Account) {
		t.Helper()
		a.Provider = "anthropic"
		if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", a); err != nil {
			t.Fatal(err)
		}
	}
	tokens := []resource.Quota{{Name: "tokens", Limit: 10, ResetsAt: now.Add(time.Hour)}}
	report(resource.Account{Name: "claude", Quotas: tokens})
	report(resource.Account{Name: "claude-2", Quotas: tokens})
	if n := left(); n != 2 {
		t.Fatalf("%d quotas are kept, want 2", n)
	}
	report(resource.Account{Name: "claude", Gone: true})
	if n := left(); n != 1 {
		t.Errorf("%d quotas are kept, want claude-2's alone", n)
	}
}
