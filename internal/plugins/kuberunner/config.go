// Package kuberunner is the runner plugin for Kubernetes: it runs each
// leased step as a job on the node its lease holds, in one namespace,
// with the lease's caps as the pod's requests, and streams what the step
// writes. It reaches the cluster with the service account of the pod it
// runs in only, never a kubeconfig file.
package kuberunner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// The plugin's name, kind and version, as its manifest gives them.
const (
	Name    = "kubernetes"
	Kind    = "runner"
	Version = "0.1.0"
)

// ServiceAccount is where a pod's service account token and the
// cluster's certificate are, as rest.InClusterConfig reads them.
const ServiceAccount = "/var/run/secrets/kubernetes.io/serviceaccount"

// Manifest is the plugin's manifest, which its publisher signs with its
// program and ships beside it as PROGRAM.manifest.json.
//
//go:embed manifest.json
var Manifest []byte

// config is what the runner was granted, and its client.
type config struct {
	client    kubernetes.Interface
	namespace string
	image     string
	// nodes are the nodes steps may run on, by name. A node named
	// customer/name is that customer's alone.
	nodes map[string]bool
	// steps checks that an agent signed each step.
	steps *stepsign.Checker
	// floor is the least a step is held at.
	floor runner.Floor
}

// The client's request rate: each running step reads its pod about once
// a second, so client-go's default of 5 a second would hold up steps
// past a few at a time.
const (
	clientQPS   = 50
	clientBurst = 100
)

// configure checks the grants, api, namespace, image, nodes, step_keys and
// min_caps, and makes a client with the service account in saDir. It is rest.InClusterConfig
// with the API server's address granted, since the plugin starts with no
// environment to find it in.
func configure(g map[string]string, saDir string) (*config, error) {
	u, err := url.Parse(g["api"])
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("kuberunner: api is not the API server's https address, such as https://kubernetes.default.svc")
	}
	if errs := validation.IsDNS1123Label(g["namespace"]); len(errs) > 0 {
		return nil, fmt.Errorf("kuberunner: namespace %q: %s", g["namespace"], strings.Join(errs, "; "))
	}
	if img := g["image"]; img == "" || strings.ContainsFunc(img, func(r rune) bool { return r <= ' ' }) {
		return nil, errors.New("kuberunner: image is not an image's name")
	}
	nodes := map[string]bool{}
	for _, n := range strings.Fields(g["nodes"]) {
		_, name, ok := plugins.GrantName(n)
		if !ok {
			return nil, fmt.Errorf("kuberunner: node %q is not a node's name, or customer/name", n)
		}
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			return nil, fmt.Errorf("kuberunner: node %q: %s", n, strings.Join(errs, "; "))
		}
		nodes[n] = true
	}
	if len(nodes) == 0 {
		return nil, errors.New("kuberunner: nodes names no node steps may run on")
	}
	steps, err := stepsign.NewChecker(g["step_keys"], nil)
	if err != nil {
		return nil, fmt.Errorf("kuberunner: %w", err)
	}
	floor, err := runner.ParseFloor(g["min_caps"])
	if err != nil {
		return nil, fmt.Errorf("kuberunner: %w", err)
	}
	token, ca := filepath.Join(saDir, "token"), filepath.Join(saDir, "ca.crt")
	for _, f := range []string{token, ca} {
		if _, err := os.Stat(f); err != nil {
			return nil, fmt.Errorf("kuberunner: no service account here: %w", err)
		}
	}
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:            u.String(),
		BearerTokenFile: token,
		TLSClientConfig: rest.TLSClientConfig{CAFile: ca},
		UserAgent:       "dispatchyard-kubernetes-runner/" + Version,
		QPS:             clientQPS,
		Burst:           clientBurst,
	})
	if err != nil {
		return nil, fmt.Errorf("kuberunner: %w", err)
	}
	return &config{client: client, namespace: g["namespace"], image: g["image"], nodes: nodes, steps: steps, floor: floor}, nil
}

// enforceLabel is the label by which a namespace enforces a Pod Security
// level on every pod made in it.
const enforceLabel = "pod-security.kubernetes.io/enforce"

// checkPodSecurity checks that the steps' namespace enforces Pod
// Security's restricted level. The service account may make jobs there,
// so whatever holds its token may make pods there; only that level keeps
// such pods from running privileged or reaching the node.
func (c *config) checkPodSecurity(ctx context.Context) error {
	ns, err := c.client.CoreV1().Namespaces().Get(ctx, c.namespace, metav1.GetOptions{})
	switch {
	case apierrors.IsForbidden(err):
		return fmt.Errorf("kuberunner: the service account may not read namespace %s, to check its Pod Security level: "+
			"give it get on that namespace, by name, as docs/kubernetes-runner.md shows", c.namespace)
	case err != nil:
		return fmt.Errorf("kuberunner: read namespace %s: %w", c.namespace, err)
	case ns.Labels[enforceLabel] != "restricted":
		return fmt.Errorf("kuberunner: namespace %s does not enforce Pod Security's restricted level: label it %s=restricted",
			c.namespace, enforceLabel)
	}
	return nil
}
