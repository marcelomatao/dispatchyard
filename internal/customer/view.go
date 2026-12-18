package customer

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// View is the registry of customers created through the admin API, built
// from the registry's log. Make one with NewView. It is a views.View: it
// changes only by Apply.
type View struct {
	byID map[eventlog.CustomerID]created
}

var _ views.View = (*View)(nil)

// created is one customer in the view, with the seq that recorded it.
type created struct {
	Customer
	Seq uint64 `json:"seq"`
}

// NewView returns an empty view.
func NewView() *View { return &View{byID: make(map[eventlog.CustomerID]created)} }

// Apply changes the view by one event. A customer created twice, or an
// event of its type it cannot read, is ErrMalformed: the log disagrees with
// itself. Any other type of event leaves the view as it was.
func (v *View) Apply(e eventlog.Event) error {
	if e.Type != CreatedType {
		return nil
	}
	var d createdData
	if e.SchemaVersion != schemaVersion || json.Unmarshal(e.Data, &d) != nil ||
		d.Customer == "" || string(d.Customer) != e.Subject || d.By == "" {
		return fmt.Errorf("%w: event %d", ErrMalformed, e.Seq)
	}
	if _, ok := v.byID[d.Customer]; ok {
		return fmt.Errorf("%w: event %d creates %s again", ErrMalformed, e.Seq, d.Customer)
	}
	v.byID[d.Customer] = created{
		Customer: Customer{ID: d.Customer, CreatedAt: e.Time.UTC(), CreatedBy: d.By}, Seq: e.Seq,
	}
	return nil
}

// Customer returns the created customer id.
func (v *View) Customer(id eventlog.CustomerID) (Customer, bool) {
	c, ok := v.byID[id]
	return c.Customer, ok
}

// Customers returns the created customers in the order they were created.
func (v *View) Customers() []Customer {
	all := v.ordered()
	out := make([]Customer, len(all))
	for i, c := range all {
		out[i] = c.Customer
	}
	return out
}

func (v *View) ordered() []created {
	out := make([]created, 0, len(v.byID))
	for _, c := range v.byID {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b created) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) { return json.Marshal(v.ordered()) }

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var all []created
	if err := json.Unmarshal(b, &all); err != nil {
		return fmt.Errorf("customer: restore: %w", err)
	}
	byID := make(map[eventlog.CustomerID]created, len(all))
	for _, c := range all {
		if _, ok := byID[c.ID]; ok {
			return fmt.Errorf("customer: restore: %s is in the snapshot twice", c.ID)
		}
		c.CreatedAt = c.CreatedAt.UTC()
		byID[c.ID] = c
	}
	v.byID = byID
	return nil
}
