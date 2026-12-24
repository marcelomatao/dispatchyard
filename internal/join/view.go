package join

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Code is a join code as the log tells it, without the code itself.
type Code struct {
	Machine   string    `json:"machine"`
	ExpiresAt time.Time `json:"expires_at"`
	Used      bool      `json:"used"`
}

// Machine is a machine that joined, with its latest certificate.
type Machine struct {
	Name string `json:"name"`
	// Cluster is the listed Kubernetes cluster whose node it is, or empty
	// when it joined with a code.
	Cluster  string    `json:"cluster,omitempty"`
	JoinedAt time.Time `json:"joined_at"`
	Serial   string    `json:"serial"`
	NotAfter time.Time `json:"not_after"`
}

// View is one customer's join codes and joined machines, built from the
// log. It is a views.View.
type View struct {
	codes    map[string]*Code // by code hash
	machines map[string]*Machine
}

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View {
	return &View{codes: make(map[string]*Code), machines: make(map[string]*Machine)}
}

// Apply changes the view by one event; other kinds leave it as it was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case TypeCodeMade:
		var d codeData
		if err := decode(e, &d); err != nil {
			return err
		}
		if _, ok := v.codes[d.CodeHash]; ok {
			return fmt.Errorf("join: a join code made twice")
		}
		v.codes[d.CodeHash] = &Code{Machine: d.Machine, ExpiresAt: d.ExpiresAt}
	case TypeJoined:
		var d certData
		if err := decode(e, &d); err != nil {
			return err
		}
		c, ok := v.codes[d.CodeHash]
		if !ok || c.Used || c.Machine != d.Machine {
			return fmt.Errorf("join: machine %q joined with a code it did not have", d.Machine)
		}
		c.Used = true
		v.machines[d.Machine] = &Machine{Name: d.Machine, JoinedAt: e.Time, Serial: d.Serial, NotAfter: d.NotAfter}
	case TypeNodeJoined:
		var d nodeData
		if err := decode(e, &d); err != nil {
			return err
		}
		if m, ok := v.machines[d.Machine]; d.Cluster == "" || ok && m.Cluster != d.Cluster {
			return fmt.Errorf("join: a node of cluster %q joined as machine %q, which is not its own", d.Cluster, d.Machine)
		}
		v.machines[d.Machine] = &Machine{Name: d.Machine, Cluster: d.Cluster, JoinedAt: e.Time, Serial: d.Serial, NotAfter: d.NotAfter}
	case TypeRenewed:
		var d certData
		if err := decode(e, &d); err != nil {
			return err
		}
		m, ok := v.machines[d.Machine]
		if !ok {
			return fmt.Errorf("join: machine %q renewed a certificate it never had", d.Machine)
		}
		m.Serial, m.NotAfter = d.Serial, d.NotAfter
	}
	return nil
}

func decode(e eventlog.Event, d any) error {
	if e.SchemaVersion != schemaVersion {
		return fmt.Errorf("join: %s has data schema version %d; this build reads %d", e.Type, e.SchemaVersion, schemaVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(e.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(d); err != nil {
		return fmt.Errorf("join: read %s data: %w", e.Type, err)
	}
	return nil
}

// Code returns the join code whose SHA-256 is hash, in hex.
func (v *View) Code(hash string) (Code, bool) {
	c, ok := v.codes[hash]
	if !ok {
		return Code{}, false
	}
	return *c, true
}

// Machine returns the joined machine called name.
func (v *View) Machine(name string) (Machine, bool) {
	m, ok := v.machines[name]
	if !ok {
		return Machine{}, false
	}
	return *m, true
}

type snapshot struct {
	Codes    map[string]*Code    `json:"codes"`
	Machines map[string]*Machine `json:"machines"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) { return json.Marshal(snapshot{v.codes, v.machines}) }

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var s snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("join: restore: %w", err)
	}
	*v = View{codes: s.Codes, machines: s.Machines}
	if v.codes == nil {
		v.codes = make(map[string]*Code)
	}
	if v.machines == nil {
		v.machines = make(map[string]*Machine)
	}
	return nil
}
