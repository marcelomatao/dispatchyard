// Package kubenode is how a node of a Kubernetes cluster proves which node
// it is: with the service account token the kubelet projects into its node
// agent's pod. The cluster signs the token, and binds it to the pod and to
// the node the pod runs on, so it needs no join code. The package checks
// tokens offline, against the clusters an admin listed and their public
// keys: it never reaches a cluster and holds no credentials for one.
package kubenode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const (
	// MaxTokenLife is the longest life a token may have been issued with.
	// The kubelet replaces a projected token well before it expires, so a
	// longer one was made by hand, or is not a projected token.
	MaxTokenLife = time.Hour
	// maxTokenBytes and maxKeysBytes bound what is read before a check.
	maxTokenBytes = 8 << 10
	maxKeysBytes  = 64 << 10
	// clockSkew is how far the broker's clock may differ from a cluster's.
	clockSkew = 30 * time.Second
)

// algs are the algorithms Kubernetes signs service account tokens with.
var algs = []jose.SignatureAlgorithm{jose.RS256, jose.ES256, jose.ES384, jose.ES512}

// Errors of the package. ErrRefused says nothing of why to the token's
// holder; what it wraps says it to the broker's log, and holds no part of
// the token.
var (
	ErrRefused = errors.New("kubenode: the token is not one of a listed cluster's node agent")
	ErrInvalid = errors.New("kubenode: invalid")
)

// Cluster is one cluster whose node agents join with their tokens, for one
// customer.
type Cluster struct {
	// Name names the cluster in the broker's log, unique in the list.
	Name string
	// Issuer is the cluster's service account issuer, as its tokens' iss
	// says it. Many clusters share one, such as
	// https://kubernetes.default.svc.cluster.local, so their keys tell them
	// apart.
	Issuer string
	// KeysFile is the cluster's public signing keys, a JSON Web Key Set, as
	// its API server serves it at /openid/v1/jwks. It is read at each check,
	// so replacing it is enough when the cluster's keys change.
	KeysFile string
	// Audience is what the agents' tokens are issued for, and nothing else.
	Audience string
	// ServiceAccount is the node agents' own, NAMESPACE/NAME.
	ServiceAccount string
	// Customer is the customer the cluster's nodes join.
	Customer eventlog.CustomerID
}

// Node is what a checked token says.
type Node struct {
	Cluster  string
	Customer eventlog.CustomerID
	// Name is the node's name and PodUID the uid of its agent's pod.
	Name, PodUID string
}

// Verifier checks node agents' tokens. It is safe for concurrent use.
type Verifier struct {
	clusters []Cluster
	now      func() time.Time
}

// claims are the claims of a token bound to a pod.
type claims struct {
	jwt.Claims
	Kubernetes struct {
		Namespace string `json:"namespace"`
		Node      struct {
			Name string `json:"name"`
		} `json:"node"`
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// New returns a Verifier for clusters, by the clock now, nil meaning
// time.Now. Each cluster needs every field, a name of its own, and a
// readable keys file; two that share an issuer and a service account may
// not share a key, since nothing would tell their nodes apart.
func New(clusters []Cluster, now func() time.Time) (*Verifier, error) {
	if now == nil {
		now = time.Now
	}
	names := make(map[string]bool, len(clusters))
	owners := make(map[[4]string]string)
	for i, c := range clusters {
		for _, f := range []struct{ name, v string }{
			{"name", c.Name}, {"issuer", c.Issuer}, {"keys_file", c.KeysFile},
			{"audience", c.Audience}, {"service_account", c.ServiceAccount}, {"customer", string(c.Customer)},
		} {
			if f.v == "" || strings.TrimSpace(f.v) != f.v {
				return nil, fmt.Errorf("%w: cluster %d: %s is empty or has white space around it", ErrInvalid, i+1, f.name)
			}
		}
		ns, name, ok := strings.Cut(c.ServiceAccount, "/")
		if !ok || ns == "" || name == "" || strings.ContainsAny(c.ServiceAccount, ": ") || strings.Contains(name, "/") {
			return nil, fmt.Errorf("%w: cluster %q: service_account is not NAMESPACE/NAME", ErrInvalid, c.Name)
		}
		if names[c.Name] {
			return nil, fmt.Errorf("%w: two clusters are named %q", ErrInvalid, c.Name)
		}
		names[c.Name] = true
		keys, err := readKeys(c.KeysFile)
		if err != nil {
			return nil, fmt.Errorf("%w: cluster %q: %w", ErrInvalid, c.Name, err)
		}
		for _, k := range keys {
			at := [4]string{c.Issuer, c.ServiceAccount, c.Audience, k.KeyID}
			if other, ok := owners[at]; ok {
				return nil, fmt.Errorf("%w: clusters %q and %q share an issuer, a service account, an audience and a key: "+
					"nothing tells their nodes apart", ErrInvalid, other, c.Name)
			}
			owners[at] = c.Name
		}
	}
	return &Verifier{clusters: append([]Cluster(nil), clusters...), now: now}, nil
}

// Verify checks raw, a node agent's token, and returns the node it names.
// Every refusal wraps ErrRefused. A keys file that cannot be read refuses
// its cluster's tokens, rather than trust keys read before.
func (v *Verifier) Verify(raw string) (Node, error) {
	if raw == "" || len(raw) > maxTokenBytes {
		return Node{}, fmt.Errorf("%w: a token of %d bytes", ErrRefused, len(raw))
	}
	tok, err := jwt.ParseSigned(raw, algs)
	if err != nil || len(tok.Headers) != 1 || tok.Headers[0].KeyID == "" {
		return Node{}, fmt.Errorf("%w: not a signed token with a key id", ErrRefused)
	}
	// Read before the signature is checked only to pick the clusters whose
	// keys to check it with; what is used below was signed.
	var unsafe jwt.Claims
	if err := tok.UnsafeClaimsWithoutVerification(&unsafe); err != nil {
		return Node{}, fmt.Errorf("%w: no claims", ErrRefused)
	}
	var found *Node
	why := errors.New("from no listed cluster and service account")
	for _, c := range v.clusters {
		if unsafe.Issuer != c.Issuer || unsafe.Subject != subject(c.ServiceAccount) {
			continue
		}
		n, err := v.verifyFor(c, tok)
		if err != nil {
			why = fmt.Errorf("cluster %q: %w", c.Name, err)
			continue
		}
		if found != nil {
			return Node{}, fmt.Errorf("%w: clusters %q and %q both hold its key", ErrRefused, found.Cluster, n.Cluster)
		}
		found = &n
	}
	if found == nil {
		return Node{}, fmt.Errorf("%w: %w", ErrRefused, why)
	}
	return *found, nil
}

func subject(account string) string {
	ns, name, _ := strings.Cut(account, "/")
	return "system:serviceaccount:" + ns + ":" + name
}

func (v *Verifier) verifyFor(c Cluster, tok *jwt.JSONWebToken) (Node, error) {
	keys, err := readKeys(c.KeysFile)
	if err != nil {
		return Node{}, err
	}
	h := tok.Headers[0]
	var key *jose.JSONWebKey
	for i := range keys {
		if keys[i].KeyID == h.KeyID && (keys[i].Algorithm == "" || keys[i].Algorithm == h.Algorithm) {
			key = &keys[i]
		}
	}
	if key == nil {
		return Node{}, errors.New("signed with a key that is not in the keys file")
	}
	var cl claims
	if err := tok.Claims(key.Key, &cl); err != nil {
		return Node{}, errors.New("the signature does not verify")
	}
	ns, _, _ := strings.Cut(c.ServiceAccount, "/")
	switch {
	case cl.Issuer != c.Issuer || cl.Subject != subject(c.ServiceAccount) || cl.Kubernetes.Namespace != ns:
		return Node{}, errors.New("from another service account")
	case len(cl.Audience) != 1 || cl.Audience[0] != c.Audience:
		return Node{}, errors.New("issued for another audience, or for more than one")
	case cl.Expiry == nil || cl.IssuedAt == nil:
		return Node{}, errors.New("no issue or expiry time")
	case cl.ValidateWithLeeway(jwt.Expected{Time: v.now()}, clockSkew) != nil:
		return Node{}, errors.New("expired or not yet valid")
	case cl.Expiry.Time().Sub(cl.IssuedAt.Time()) > MaxTokenLife:
		return Node{}, fmt.Errorf("issued for longer than %v", MaxTokenLife)
	case cl.Kubernetes.Pod.UID == "" || cl.Kubernetes.Node.Name == "":
		return Node{}, errors.New("not bound to a pod on a node: the cluster needs Kubernetes 1.30 or later")
	}
	return Node{Cluster: c.Name, Customer: c.Customer, Name: cl.Kubernetes.Node.Name, PodUID: cl.Kubernetes.Pod.UID}, nil
}

// readKeys reads the public signing keys in the key set at path, each with
// an id of its own. A private key there is an error: the file needs none.
func readKeys(path string) ([]jose.JSONWebKey, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("keys_file: %w", err)
	}
	// The file is only read, so a failed close loses nothing.
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxKeysBytes+1))
	if err != nil {
		return nil, fmt.Errorf("keys_file: %w", err)
	}
	if len(b) > maxKeysBytes {
		return nil, fmt.Errorf("keys_file %s is over %d bytes", path, maxKeysBytes)
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(b, &set); err != nil {
		return nil, fmt.Errorf("keys_file %s is not a JSON Web Key Set", path)
	}
	var keys []jose.JSONWebKey
	ids := make(map[string]bool)
	for _, k := range set.Keys {
		switch {
		case !k.Valid() || !k.IsPublic():
			return nil, fmt.Errorf("keys_file %s holds a key that is not a public one", path)
		case k.Use != "" && k.Use != "sig":
			continue
		case k.KeyID == "" || ids[k.KeyID]:
			return nil, fmt.Errorf("keys_file %s holds a key with no id of its own", path)
		}
		ids[k.KeyID] = true
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("keys_file %s holds no signing key", path)
	}
	return keys, nil
}
