package kubenode

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const issuer = "https://kubernetes.default.svc.cluster.local"

var t0 = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

func clock() time.Time { return t0 }

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// writeKeys writes the key set of the given keys to path.
func writeKeys(t *testing.T, path string, keys ...jose.JSONWebKey) {
	t.Helper()
	b, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func public(k *ecdsa.PrivateKey, id string) jose.JSONWebKey {
	return jose.JSONWebKey{Key: &k.PublicKey, KeyID: id, Algorithm: "ES256", Use: "sig"}
}

// token signs claims with k as the key id. A nil value drops a claim.
func token(t *testing.T, k *ecdsa.PrivateKey, id string, change map[string]any) string {
	t.Helper()
	c := map[string]any{
		"iss": issuer, "sub": "system:serviceaccount:dy-nodes:agent", "aud": []string{"dispatchyard"},
		"iat": t0.Unix(), "nbf": t0.Unix(), "exp": t0.Add(10 * time.Minute).Unix(), "jti": "a",
		"kubernetes.io": map[string]any{
			"namespace": "dy-nodes", "serviceaccount": map[string]any{"name": "agent", "uid": "s1"},
			"pod": map[string]any{"name": "agent-x", "uid": "p1"}, "node": map[string]any{"name": "node-1", "uid": "n1"},
		},
	}
	maps.Copy(c, change)
	maps.DeleteFunc(c, func(_ string, v any) bool { return v == nil })
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k}, (&jose.SignerOptions{}).WithHeader("kid", id))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(s).Claims(c).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func cluster(name, keys string, customer eventlog.CustomerID) Cluster {
	return Cluster{Name: name, Issuer: issuer, KeysFile: keys, Audience: "dispatchyard", ServiceAccount: "dy-nodes/agent", Customer: customer}
}

// Two clusters that share an issuer and a service account's name, as most
// do, are told apart by their keys: a node joins its own cluster's
// customer.
func TestVerify(t *testing.T) {
	dir := t.TempDir()
	east, west := newKey(t), newKey(t)
	eastFile, westFile := filepath.Join(dir, "east.json"), filepath.Join(dir, "west.json")
	writeKeys(t, eastFile, public(east, "e"))
	writeKeys(t, westFile, public(west, "w"))
	v, err := New([]Cluster{cluster("east", eastFile, "acme"), cluster("west", westFile, "globex")}, clock)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := v.Verify(token(t, east, "e", nil)); err != nil || n != (Node{Cluster: "east", Customer: "acme", Name: "node-1", PodUID: "p1"}) {
		t.Errorf("east's node: %+v, %v", n, err)
	}
	if n, err := v.Verify(token(t, west, "w", nil)); err != nil || n.Customer != "globex" || n.Cluster != "west" {
		t.Errorf("west's node: %+v, %v", n, err)
	}
	// A cluster that changed its keys needs only a new file, and a key taken
	// out of it counts no more.
	next := newKey(t)
	writeKeys(t, eastFile, public(next, "e2"))
	if _, err := v.Verify(token(t, next, "e2", nil)); err != nil {
		t.Errorf("a key added to the file: %v", err)
	}
	if _, err := v.Verify(token(t, east, "e", nil)); !errors.Is(err, ErrRefused) {
		t.Errorf("a key taken out of the file: %v, want ErrRefused", err)
	}
	if err := os.Remove(westFile); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(token(t, west, "w", nil)); !errors.Is(err, ErrRefused) {
		t.Errorf("with no keys file: %v, want ErrRefused", err)
	}
}

func TestVerifyRefuses(t *testing.T) {
	k, other := newKey(t), newKey(t)
	file := filepath.Join(t.TempDir(), "keys.json")
	writeKeys(t, file, public(k, "e"))
	v, err := New([]Cluster{cluster("east", file, "acme")}, clock)
	if err != nil {
		t.Fatal(err)
	}
	kube := func(ns, pod, node string) map[string]any {
		return map[string]any{"kubernetes.io": map[string]any{
			"namespace": ns, "pod": map[string]any{"uid": pod}, "node": map[string]any{"name": node},
		}}
	}
	good := token(t, k, "e", nil)
	parts := strings.Split(good, ".")
	hs, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte(strings.Repeat("k", 32))},
		(&jose.SignerOptions{}).WithHeader("kid", "e"))
	if err != nil {
		t.Fatal(err)
	}
	hmac, err := jwt.Signed(hs).Claims(jwt.Claims{Issuer: issuer}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ raw, why string }{
		"nothing":                 {"", "0 bytes"},
		"not a token":             {"dyj1.acme.x", "not a signed token"},
		"too long":                {good + strings.Repeat("a", maxTokenBytes), "bytes"},
		"an HMAC":                 {hmac, "not a signed token"},
		"another cluster's key":   {token(t, other, "e", nil), "signature"},
		"an unknown key":          {token(t, k, "x", nil), "not in the keys file"},
		"changed claims":          {parts[0] + "." + strings.Split(token(t, k, "e", map[string]any{"jti": "b"}), ".")[1] + "." + parts[2], "signature"},
		"another issuer":          {token(t, k, "e", map[string]any{"iss": "https://x"}), "no listed cluster"},
		"another service account": {token(t, k, "e", map[string]any{"sub": "system:serviceaccount:dy-nodes:default"}), "no listed cluster"},
		"another namespace":       {token(t, k, "e", kube("default", "p1", "node-1")), "another service account"},
		"the API's audience":      {token(t, k, "e", map[string]any{"aud": []string{issuer}}), "audience"},
		"two audiences":           {token(t, k, "e", map[string]any{"aud": []string{"dispatchyard", issuer}}), "audience"},
		"no audience":             {token(t, k, "e", map[string]any{"aud": nil}), "audience"},
		"expired":                 {token(t, k, "e", map[string]any{"iat": t0.Add(-time.Hour).Unix(), "exp": t0.Add(-time.Minute).Unix()}), "expired"},
		"not yet valid":           {token(t, k, "e", map[string]any{"nbf": t0.Add(time.Minute).Unix()}), "expired or not yet"},
		"no expiry":               {token(t, k, "e", map[string]any{"exp": nil}), "expiry"},
		"no issue time":           {token(t, k, "e", map[string]any{"iat": nil}), "expiry"},
		"a year's life":           {token(t, k, "e", map[string]any{"exp": t0.Add(365 * 24 * time.Hour).Unix()}), "longer than"},
		"no pod":                  {token(t, k, "e", kube("dy-nodes", "", "node-1")), "not bound to a pod"},
		"no node":                 {token(t, k, "e", kube("dy-nodes", "p1", "")), "not bound to a pod"},
	} {
		n, err := v.Verify(c.raw)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.why) || n != (Node{}) {
			t.Errorf("%s: %+v, %v; want ErrRefused with %q", name, n, err, c.why)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	k := newKey(t)
	dir := t.TempDir()
	file := func(name string, keys ...jose.JSONWebKey) string {
		p := filepath.Join(dir, name)
		writeKeys(t, p, keys...)
		return p
	}
	good := file("good.json", public(k, "e"))
	private := file("private.json", jose.JSONWebKey{Key: k, KeyID: "e"})
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(strings.Repeat(" ", maxKeysBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	alone := func(change func(*Cluster)) []Cluster {
		c := cluster("east", good, "acme")
		change(&c)
		return []Cluster{c}
	}
	for name, c := range map[string]struct {
		clusters []Cluster
		why      string
	}{
		"no name":          {alone(func(c *Cluster) { c.Name = "" }), "name"},
		"no issuer":        {alone(func(c *Cluster) { c.Issuer = "" }), "issuer"},
		"no audience":      {alone(func(c *Cluster) { c.Audience = " " }), "audience"},
		"no customer":      {alone(func(c *Cluster) { c.Customer = "" }), "customer"},
		"a bare account":   {alone(func(c *Cluster) { c.ServiceAccount = "agent" }), "NAMESPACE/NAME"},
		"a subject":        {alone(func(c *Cluster) { c.ServiceAccount = "system:serviceaccount/a" }), "NAMESPACE/NAME"},
		"no file":          {alone(func(c *Cluster) { c.KeysFile = filepath.Join(dir, "none") }), "keys_file"},
		"a private key":    {alone(func(c *Cluster) { c.KeysFile = private }), "not a public one"},
		"a file too big":   {alone(func(c *Cluster) { c.KeysFile = big }), "over"},
		"no key":           {alone(func(c *Cluster) { c.KeysFile = file("empty.json") }), "no signing key"},
		"a key with no id": {alone(func(c *Cluster) { c.KeysFile = file("noid.json", public(k, "")) }), "no id of its own"},
		"one name twice":   {[]Cluster{cluster("east", good, "acme"), cluster("east", good, "globex")}, "two clusters"},
		"one key twice":    {[]Cluster{cluster("east", good, "acme"), cluster("west", good, "globex")}, "nothing tells"},
	} {
		if _, err := New(c.clusters, clock); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v, want ErrInvalid with %q", name, err, c.why)
		}
	}
}
