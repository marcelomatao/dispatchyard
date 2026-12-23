//go:build !linux

package node

import (
	"context"
	"errors"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Measure measures on Linux only, for now.
func (m *Meter) Measure(context.Context) (resource.Machine, error) {
	return resource.Machine{}, errors.New("node: the node agent measures on Linux only, for now")
}
