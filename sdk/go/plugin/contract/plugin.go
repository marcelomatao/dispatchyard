package contract

import (
	"testing"

	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// Plugin checks the promises that a plugin of any kind makes, for which the
// broker ends one that breaks them: it answers the health service, and says
// that it is what its manifest says.
func Plugin(t *testing.T, conn grpc.ClientConnInterface, manifest []byte) {
	t.Helper()
	m, err := plugins.ParseManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	h, err := healthpb.NewHealthClient(conn).Check(ctx(t), &healthpb.HealthCheckRequest{})
	if err != nil || h.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Errorf("the health service answers %v, %v; want SERVING", h.GetStatus(), err)
	}
	d, err := pluginv1.NewPluginClient(conn).Describe(ctx(t), &pluginv1.DescribeRequest{})
	if err != nil || d.GetName() != m.Name || d.GetKind() != m.Kind || d.GetVersion() != m.Version {
		t.Errorf("Describe = %v, %v; want what the manifest says: %s, %s, %s", d, err, m.Name, m.Kind, m.Version)
	}
}
