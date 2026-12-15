package memory_test

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func TestConformance(t *testing.T) {
	storetest.Run(t, func(*testing.T) eventlog.Store { return memory.New() })
}
