package kubenodetest

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
)

// The tokens made here pass the real check, so a test that uses them fails
// for its own reason only.
func TestToken(t *testing.T) {
	c := New(t, "east", "acme")
	v, err := kubenode.New([]kubenode.Cluster{c.Cluster}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := v.Verify(c.Token(t, "node-1", time.Now())); err != nil || n.Name != "node-1" || n.Customer != "acme" {
		t.Errorf("Verify = %+v, %v", n, err)
	}
}
