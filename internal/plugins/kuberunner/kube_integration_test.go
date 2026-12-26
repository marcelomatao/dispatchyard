//go:build integration && linux

package kuberunner

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/contract"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
)

// The cluster the test runs steps on: its API server's address, a
// namespace, and the node to run them on. CI's kubernetes-runner job
// makes a kind cluster, and puts a service account's token and the
// cluster's certificate where a pod's are; elsewhere the test skips.
const (
	kubeAPIEnv       = "DISPATCHYARD_TEST_KUBE_API"
	kubeNamespaceEnv = "DISPATCHYARD_TEST_KUBE_NAMESPACE"
	kubeNodeEnv      = "DISPATCHYARD_TEST_KUBE_NODE"
)

// The plugin, run by the plugin host with the service account's rights
// only, passes the contract every runner must pass, and runs steps as
// jobs on a real cluster: one that ends streams its
// output and its exit code, its pod has the lease's caps, and one that is
// stopped ends, with its job gone.
func TestIntegrationKubernetesRunnerRunsStepsAsJobs(t *testing.T) {
	api, ns, node := os.Getenv(kubeAPIEnv), os.Getenv(kubeNamespaceEnv), os.Getenv(kubeNodeEnv)
	if api == "" || ns == "" || node == "" {
		t.Skip(kubeAPIEnv + ", " + kubeNamespaceEnv + " and " + kubeNodeEnv + " are not set: no cluster to run steps on")
	}
	grants := map[string]string{"api": api, "namespace": ns, "image": testImage, "nodes": node, "cluster": api, "step_keys": "none"}
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-kubernetes-runner",
		"dispatchyard-kubernetes-runner", Manifest, grants)
	plugin := plugintest.Start(t, a)
	client := runnerv1.NewRunnerClient(plugin.Conn)
	t.Run("contract", func(t *testing.T) { contract.Runner(t, plugin.Conn, node) })
	cfg, err := configure(grants, ServiceAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a signature counts once for two brokers", func(t *testing.T) {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		a.Plugins[0].Grants["step_keys"] = "acme=" + plugins.PublicKeyText(pub)
		contract.SignedOnce(t, plugintest.Start(t, a).Conn, plugintest.Start(t, a).Conn, "acme", node, key)
		// The mark's job is finished at once, so the cluster deletes it in time.
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			jobs, err := cfg.client.BatchV1().Jobs(ns).List(t.Context(), metav1.ListOptions{LabelSelector: labelManaged + "=dispatchyard"})
			if err == nil && slices.ContainsFunc(jobs.Items, func(j batchv1.Job) bool {
				return strings.HasPrefix(j.Name, "dy-used-") && j.Status.CompletionTime != nil
			}) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no mark's job finished: %v", err)
			}
		}
	})
	run := func(lease string, argv ...string) runnerv1.Runner_RunClient {
		s, err := client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: lease, Machine: node, Argv: argv,
			Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 250}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// drain reads s to its end; ready is closed once the output holds
	// "ready".
	drain := func(s runnerv1.Runner_RunClient, ready chan<- struct{}) (string, *runnerv1.Exited) {
		var out strings.Builder
		var exited *runnerv1.Exited
		for {
			e, err := s.Recv()
			if errors.Is(err, io.EOF) {
				return out.String(), exited
			}
			if err != nil {
				// The test may be over by now: say it in the output.
				out.WriteString("\nthe stream ended: " + err.Error())
				return out.String(), exited
			}
			out.Write(e.GetOutput().GetData())
			if ready != nil && strings.Contains(out.String(), "ready") {
				close(ready)
				ready = nil
			}
			if e.GetExited() != nil {
				exited = e.GetExited()
			}
		}
	}

	out, exited := drain(run("lse_KUBE1", "sh", "-c", "echo out; echo err >&2; exit 3"), nil)
	if !strings.Contains(out, "out") || !strings.Contains(out, "err") || exited.GetCode() != 3 {
		t.Errorf("a step that exits 3: %q, %v", out, exited)
	}

	ready := make(chan struct{})
	ended := make(chan *runnerv1.Exited, 1)
	s := run("lse_KUBE2", "sh", "-c", "echo ready; sleep 300")
	go func() { _, e := drain(s, ready); ended <- e }()
	select {
	case <-ready:
	case <-time.After(3 * time.Minute):
		t.Fatal("the step never started")
	}
	pods, err := cfg.client.CoreV1().Pods(ns).List(t.Context(), metav1.ListOptions{LabelSelector: labelJob + "=" + jobName("lse_KUBE2")})
	if err != nil || len(pods.Items) != 1 {
		t.Fatalf("the step's pod: %v, %v", pods, err)
	}
	p := pods.Items[0]
	if p.Spec.NodeName != node || p.Spec.Containers[0].Resources.Requests.Memory().Value() != 64<<20 {
		t.Errorf("the pod runs on %s with %v; want %s and the lease's memory", p.Spec.NodeName, p.Spec.Containers[0].Resources, node)
	}
	if _, err := client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_KUBE2", Grace: durationpb.New(time.Second)}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-ended:
		if e.GetCode() != -1 || e.GetSignal() == "" {
			t.Errorf("a stopped step: %v, want ended by a signal", e)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the stopped step did not end")
	}
	for _, job := range []string{jobName("lse_KUBE1"), jobName("lse_KUBE2")} {
		if _, err := cfg.client.BatchV1().Jobs(ns).Get(t.Context(), job, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("job %s after its step ended: %v, want it gone", job, err)
		}
	}
}
