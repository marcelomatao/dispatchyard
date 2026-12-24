//go:build integration

package kubenode

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// A real cluster's token: the kubelet projected it into a pod, and it names
// the node the pod runs on. The kubernetes-runner CI job sets the variables.
func TestIntegrationARealNodesToken(t *testing.T) {
	file, keys := os.Getenv("DISPATCHYARD_TEST_NODE_TOKEN_FILE"), os.Getenv("DISPATCHYARD_TEST_NODE_KEYS_FILE")
	issuer, node := os.Getenv("DISPATCHYARD_TEST_NODE_ISSUER"), os.Getenv("DISPATCHYARD_TEST_KUBE_NODE")
	if file == "" || keys == "" || issuer == "" || node == "" {
		t.Skip("DISPATCHYARD_TEST_NODE_TOKEN_FILE, _NODE_KEYS_FILE, _NODE_ISSUER and _KUBE_NODE name no cluster's token")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSpace(string(b))
	c := Cluster{Name: "ci", Issuer: issuer, KeysFile: keys, Audience: "dispatchyard", ServiceAccount: "joining/agent", Customer: "acme"}
	v, err := New([]Cluster{c}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := v.Verify(raw); err != nil || n.Name != node || n.PodUID == "" || n.Customer != "acme" {
		t.Errorf("Verify = %+v, %v; want node %s", n, err, node)
	}
	c.Audience = "another"
	if v, err = New([]Cluster{c}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(raw); !errors.Is(err, ErrRefused) {
		t.Errorf("for another audience: %v, want ErrRefused", err)
	}
}
