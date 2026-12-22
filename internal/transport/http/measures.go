package httptransport

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/measures"
)

// The measures page's window: the days before now it covers, unless the
// "days" parameter names another number up to maxMeasureDays.
const (
	defaultMeasureDays = 30
	maxMeasureDays     = 366
)

// measureRow is one measure as the page shows it.
type measureRow struct {
	Key, Name, Value, Basis, FedBy, Direction string
	From, To                                  *stamp
	HasValue                                  bool
}

// measuresPage is a customer's measures over one window.
type measuresPage struct {
	Days int
	Rows []measureRow
}

// measuresOf shows the seven measures of how the broker is doing, read
// from a customer's log over the days before now: each with its value, or
// none, how many items it stands on, its window and the way it should move.
func (b *board) measuresOf(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	days := defaultMeasureDays
	if s := r.URL.Query().Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxMeasureDays {
			b.fail(w, r, http.StatusBadRequest, fmt.Sprintf("The window is a number of days from 1 to %d.", maxMeasureDays))
			return
		}
		days = n
	}
	if b.Events == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no event log.")
		return
	}
	now := b.now().UTC()
	ms, err := measures.Compute(r.Context(), b.Events, c, measures.Window{
		From: now.Add(-time.Duration(days) * 24 * time.Hour), To: now,
	})
	if err != nil {
		b.internal(w, r, "measures not computed", err)
		return
	}
	out := measuresPage{Days: days}
	for _, m := range ms {
		row := measureRow{
			Key: m.Key, Name: m.Name, FedBy: m.FedBy, HasValue: m.HasValue,
			Basis: fmt.Sprintf("%d %s", m.Count, m.Of), Direction: m.Direction.String(),
			From: stampOf(m.Window.From), To: stampOf(m.Window.To),
		}
		switch {
		case m.HasValue:
			row.Value = measureValue(m)
		case m.FedBy != "":
			row.Value = "no data yet"
		default:
			row.Value = "no value"
		}
		out.Rows = append(out.Rows, row)
	}
	b.render(w, r, http.StatusOK, "measures", view{Title: "How it's doing", Customer: c, Page: out})
}

// measureValue is m's value as the page writes it.
func measureValue(m measures.Measure) string {
	switch m.Unit {
	case measures.Seconds:
		return (time.Duration(m.Value * float64(time.Second))).Round(time.Second).String()
	case measures.Share:
		return strconv.FormatFloat(100*m.Value, 'f', 0, 64) + "%"
	case measures.PerHour:
		return strconv.FormatFloat(m.Value, 'f', 1, 64) + " an hour"
	default:
		return strconv.FormatFloat(m.Value, 'f', -1, 64)
	}
}
