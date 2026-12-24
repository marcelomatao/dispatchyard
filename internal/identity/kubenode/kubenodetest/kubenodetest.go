// Package kubenodetest makes a Kubernetes cluster's signing key and node
// agents' tokens, for tests that need no cluster.
package kubenodetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
)

// Cluster is a cluster with a signing key of its own.
type Cluster struct {
	kubenode.Cluster
	key *ecdsa.PrivateKey
}

// New returns a cluster called name whose nodes join customer, with its
// keys file in a folder of t's.
func New(t *testing.T, name string, customer eventlog.CustomerID) *Cluster {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &key.PublicKey, KeyID: name, Algorithm: "ES256", Use: "sig"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return &Cluster{key: key, Cluster: kubenode.Cluster{
		Name: name, Issuer: "https://kubernetes.default.svc.cluster.local", KeysFile: file,
		Audience: "dispatchyard", ServiceAccount: "dy-nodes/agent", Customer: customer,
	}}
}

// Token returns the token of the agent's pod on node, issued at.
func (c *Cluster) Token(t *testing.T, node string, at time.Time) string {
	t.Helper()
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: c.key},
		(&jose.SignerOptions{}).WithHeader("kid", c.Name))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(s).Claims(jwt.Claims{
		Issuer: c.Issuer, Subject: "system:serviceaccount:dy-nodes:agent", Audience: jwt.Audience{c.Audience},
		IssuedAt: jwt.NewNumericDate(at), NotBefore: jwt.NewNumericDate(at), Expiry: jwt.NewNumericDate(at.Add(10 * time.Minute)),
	}).Claims(map[string]any{"kubernetes.io": map[string]any{
		"namespace": "dy-nodes", "node": map[string]any{"name": node}, "pod": map[string]any{"uid": "pod-on-" + node},
	}}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
