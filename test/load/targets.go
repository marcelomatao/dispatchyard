package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Targets are the load to make and what the broker must keep to under it.
type Targets struct {
	// About says where the numbers come from.
	About string `json:"about"`
	// Peak is the most that one hour of real use asks for, and Safety how
	// many times that the test makes.
	Peak struct {
		Agents             int     `json:"agents"`
		LeasesPerAgentHour float64 `json:"leases_per_agent_hour"`
		BlockersPerLease   float64 `json:"blockers_per_lease"`
	} `json:"peak"`
	Safety   float64 `json:"safety"`
	Duration string  `json:"duration"`
	// Customers the agents belong to, and machines their steps run on.
	Customers int `json:"customers"`
	Machines  int `json:"machines"`
	// Limits, in milliseconds, are by operation: 99 of 100 must take less.
	Limits map[string]float64 `json:"p99_ms"`
	// ErrorsPerMillion of the calls may fail.
	ErrorsPerMillion float64 `json:"errors_per_million"`
	// MemoryMB is the most a broker may ever hold, and GrowthMBPerHour how
	// fast its memory may grow in the second half of the run. A run too
	// short to tell, under GrowthAfter, is not judged by it.
	MemoryMB        float64 `json:"memory_mb"`
	GrowthMBPerHour float64 `json:"growth_mb_per_hour"`
	GrowthAfter     string  `json:"growth_after"`
}

func readTargets(path string) (Targets, error) {
	var t Targets
	b, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return t, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return t, fmt.Errorf("%s: %w", path, err)
	}
	return t, t.check()
}

func (t Targets) check() error {
	if t.agents() < 1 || t.Customers < 1 || t.Machines < 1 || t.Peak.LeasesPerAgentHour <= 0 || t.Peak.BlockersPerLease < 0 {
		return errors.New("the targets need agents, customers, machines and leases")
	}
	for _, d := range []string{t.Duration, t.GrowthAfter} {
		if _, err := time.ParseDuration(d); err != nil {
			return err
		}
	}
	return nil
}

// agents is how many agents run at once: the peak's, times the safety factor.
func (t Targets) agents() int { return int(float64(t.Peak.Agents)*t.Safety + 0.5) }

// between is how long an agent waits from one lease to the next. The safety
// factor is on the number of agents alone, so that the load is that many
// times the peak's and not its square.
func (t Targets) between() time.Duration {
	return time.Duration(float64(time.Hour) / t.Peak.LeasesPerAgentHour)
}

func (t Targets) duration() time.Duration {
	d, _ := time.ParseDuration(t.Duration)
	return d
}

func (t Targets) growthAfter() time.Duration {
	d, _ := time.ParseDuration(t.GrowthAfter)
	return d
}
