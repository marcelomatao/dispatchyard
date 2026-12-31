package learning

import (
	"encoding/json"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// FewRuns is how many runs a learned value needs behind it not to be shown
// as weak.
const FewRuns = 30

// Describe says what a learned value of loop is, in words.
func Describe(loop string, v learned.Value) string {
	switch loop {
	case lease.SizesLoop:
		var r lease.Room
		if json.Unmarshal(v.Data, &r) == nil {
			return fmt.Sprintf("%.1f GiB of memory and %.1f GiB of disk", float64(r.MemoryBytes)/(1<<30), float64(r.DiskBytes)/(1<<30))
		}
	case lease.PlacementLoop:
		var p lease.Pace
		if json.Unmarshal(v.Data, &p) == nil {
			return fmt.Sprintf("%.2f times the usual time, and %.0f%% more of them fail", p.Slowness, p.Failed*100)
		}
	case lease.ModelsLoop:
		var r lease.ModelRecord
		if json.Unmarshal(v.Data, &r) == nil {
			s := fmt.Sprintf("%.0f calls succeeded and %.0f failed", r.Succeeded, r.Failed)
			if r.High != (lease.Record{}) {
				s += fmt.Sprintf("; of level C and D, %.0f and %.0f", r.High.Succeeded, r.High.Failed)
			}
			return s
		}
	case lease.ChangesLoop:
		var u lease.ChangeUsual
		if json.Unmarshal(v.Data, &u) == nil {
			s := fmt.Sprintf("%d lines in the middle one, and 95%% within %d", u.Median, u.P95)
			if u.PerAccepted > 0 {
				s += fmt.Sprintf("; %d lines for each that succeeded", u.PerAccepted)
			}
			return s
		}
	case lease.QuotaLoop:
		var r lease.Rate
		if json.Unmarshal(v.Data, &r) == nil {
			return fmt.Sprintf("%.0f used in an hour", r.AnHour)
		}
	}
	return string(v.Data)
}
