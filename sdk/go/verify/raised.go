package verify

// Raised is the content of a raise_blocker call: what the agent asked.
type Raised struct {
	Question string     `json:"question"`
	Options  []string   `json:"options,omitempty"`
	HoldsUp  string     `json:"holds_up"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Level    string     `json:"level"`
}
