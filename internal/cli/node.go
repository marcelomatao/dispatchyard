package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/observe"
)

// nodeFlags adds node's flags to fs: the node agent, which reports this
// machine's room to the brokers and keeps its certificate renewed.
func nodeFlags(fs *flag.FlagSet) runFunc {
	broker := fs.String("broker", "", "the brokers' machines' `address`, https://HOST:PORT")
	dir := fs.String("dir", defaultNodeDir, "the `folder` the machine's identity is kept in, as node join saved it")
	caFile := fs.String("broker-ca", "", "a PEM `file` of the CA that issued the brokers' TLS certificate; "+
		"empty trusts the system's")
	disk := fs.String("disk", "/", "the file system whose room is the machine's disk, by a `path` on it")
	every := fs.Duration("every", node.DefaultEvery, "how often to report the machine's room")
	cgroupRoot := fs.String("cgroup-root", "", "a cgroup v2 `folder` the agent owns, to cap leased steps in; "+
		"empty caps none")
	socket := fs.String("socket", defaultNodeSocket, "the unix socket `path` dispatchyard exec asks on, "+
		"with --cgroup-root")
	socketGroup := fs.String("socket-group", "", "the `group`, by name or id, whose members alone may ask on --socket; "+
		"empty lets every local user ask")
	minCap := fs.Uint64("min-cap", node.DefaultMinCap, "the least memory, in `bytes`, a step is held at, "+
		"whatever cap the broker answers")
	podsRoot := fs.String("kubernetes-pods", "", "on a Kubernetes node, the cgroup v2 `folder` of the kubelet's pods, "+
		"such as /sys/fs/cgroup/kubepods.slice, to hold the leases' pods at their memory in; empty holds none")
	stepsNamespace := fs.String("steps-namespace", "", "the `namespace` the Kubernetes runner runs steps in, whose pods alone "+
		"the agent holds; needed with --kubernetes-pods")
	return func(ctx context.Context, _ string, _, stderr io.Writer) int {
		u, err := brokerURL(*broker)
		if err == nil && (*every < time.Second || *every > time.Hour) {
			err = errors.New("--every must be 1s to 1h")
		}
		if err == nil && *minCap < 1<<20 {
			err = errors.New("--min-cap must be at least 1 MiB (1048576)")
		}
		var steps node.StepPods
		if err == nil {
			steps, err = stepPods(*podsRoot, *stepsNamespace, os.Getenv)
		}
		if err != nil {
			printf(stderr, "dispatchyard node: %v\n", err)
			return 2
		}
		roots, err := loadRoots(*caFile)
		if err != nil {
			printf(stderr, "dispatchyard node: %v\n", err)
			return 2
		}
		log := observe.NewLogger(stderr, nil)
		agent := &node.Agent{Broker: u, Roots: roots, Dir: *dir, Every: *every, Meter: node.NewMeter(*disk, log), Logger: log}
		if *cgroupRoot != "" {
			agent.Socket, agent.CgroupRoot = *socket, *cgroupRoot
		}
		if *socketGroup != "" {
			gid, err := lookupGroup(*socketGroup)
			if err != nil {
				printf(stderr, "dispatchyard node: --socket-group: %v\n", err)
				return 2
			}
			agent.SocketGroup = &gid
		}
		agent.PodsRoot, agent.StepPods, agent.MinCap = *podsRoot, steps, *minCap
		log.InfoContext(ctx, "node agent started", "broker", u.Host, "dir", *dir)
		err = agent.Run(ctx)
		switch {
		case errors.Is(err, node.ErrNoCgroups):
			log.ErrorContext(ctx, "node agent cannot cap steps", "err", err)
			return 2
		case errors.Is(err, join.ErrExpired):
			log.ErrorContext(ctx, "node agent stopped", "err", err)
			return 1
		case err != nil:
			log.ErrorContext(ctx, "node agent failed", "err", err)
			return 1
		}
		log.InfoContext(ctx, "node agent stopped")
		return 0
	}
}

// serviceAccount is where the kubelet mounts a pod's service account.
const serviceAccount = "/var/run/secrets/kubernetes.io/serviceaccount"

// stepPods reads which pods run steps, in namespace, from the cluster the
// agent's own pod is in; nil when it holds no pods.
func stepPods(podsRoot, namespace string, getenv func(string) string) (node.StepPods, error) {
	if (podsRoot == "") != (namespace == "") {
		return nil, errors.New("--kubernetes-pods and --steps-namespace go together")
	}
	if podsRoot == "" {
		return nil, nil
	}
	if strings.Trim(namespace, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return nil, fmt.Errorf("--steps-namespace %q is not a namespace's name", namespace)
	}
	host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("--kubernetes-pods is for a pod of the cluster: KUBERNETES_SERVICE_HOST and _PORT are not set")
	}
	return &node.KubeStepPods{API: &url.URL{Scheme: "https", Host: net.JoinHostPort(host, port)}, Namespace: namespace,
		ServiceAccount: serviceAccount}, nil
}

// defaultNodeDir is where the node's identity is kept by default.
const defaultNodeDir = "/var/lib/dispatchyard/node"

// brokerURL checks s is the brokers' machines' address, https://HOST:PORT.
func brokerURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if s == "" || err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("--broker must be https://HOST:PORT")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// loadRoots reads the PEM certificates of file, or none for the system's
// when file is empty.
func loadRoots(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("--broker-ca %s holds no PEM certificate", file)
	}
	return roots, nil
}

// lookupGroup is the id of the group named name, or name itself when it
// is a number.
func lookupGroup(name string) (int, error) {
	if id, err := strconv.Atoi(name); err == nil && id >= 0 {
		return id, nil
	}
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}
