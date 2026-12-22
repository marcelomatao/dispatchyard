package cli

import (
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A cluster elects its leader through its store's leases; a store with
// none cannot run a cluster.
func TestClusterLeadingNeedsAStoreWithLeases(t *testing.T) {
	if _, err := clusterLeading(server.AgentSessions{Store: memory.New()}); err == nil ||
		!strings.Contains(err.Error(), "leader lease") {
		t.Errorf("a store with no leases: %v", err)
	}
}
