//go:build !linux && !darwin

package node

import (
	"context"
	"errors"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Measure measures on Linux and macOS only, for now.
func (m *Meter) Measure(context.Context) (resource.Machine, error) {
	_ = m.state
	return resource.Machine{}, errors.New("node: the node agent measures on Linux and macOS only, for now")
}

// meterState is what the meter keeps between measurements: nothing yet
// on this system.
type meterState struct{}
