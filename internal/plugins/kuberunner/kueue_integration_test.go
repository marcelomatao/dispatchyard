//go:build integration && linux

package kuberunner

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
)

// The local queue of Kueue the test puts steps in, and its cluster queue,
// which has room for one step of 64 MiB at a time. The test stops and starts
// the cluster queue with kubectl, as the cluster's admin, whom the runner
// itself never is.
const (
	kueueLocalEnv   = "DISPATCHYARD_TEST_KUEUE_LOCALQUEUE"
	kueueClusterEnv = "DISPATCHYARD_TEST_KUEUE_CLUSTERQUEUE"
)

// On a cluster with Kueue, a leased step for a queue starts when Kueue has
// room for it, on the node Kueue's flavor and the scheduler gave it; one whose
// room Kueue takes back ends, and does not run again when there is room.
func TestIntegrationKueueDecidesWhenAStepStarts(t *testing.T) {
	api, ns, node := os.Getenv(kubeAPIEnv), os.Getenv(kubeNamespaceEnv), os.Getenv(kubeNodeEnv)
	local, cluster := os.Getenv(kueueLocalEnv), os.Getenv(kueueClusterEnv)
	if api == "" || ns == "" || node == "" || local == "" || cluster == "" {
		t.Skip("no cluster with Kueue: " + kueueLocalEnv + " or another setting is not set")
	}
	grants := map[string]string{"api": api, "namespace": ns, "image": testImage, "nodes": "none", "queues": "builders=" + local,
		"cluster": api, "step_keys": "none"}
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-kubernetes-runner",
		"dispatchyard-kubernetes-runner", Manifest, grants)
	client := runnerv1.NewRunnerClient(plugintest.Start(t, a).Conn)
	cfg, err := configure(grants, ServiceAccount)
	if err != nil {
		t.Fatal(err)
	}
	type event struct {
		started *runnerv1.Started
		exited  *runnerv1.Exited
		err     error
	}
	run := func(lease, script string) <-chan event {
		s, err := client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: lease, Machine: "builders", Argv: []string{"sh", "-c", script},
			Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 100}})
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan event, 2)
		go func() {
			for {
				e, err := s.Recv()
				switch {
				case err != nil:
					out <- event{err: err}
					return
				case e.GetStarted() != nil:
					out <- event{started: e.GetStarted()}
				case e.GetExited() != nil:
					out <- event{exited: e.GetExited()}
					return
				}
			}
		}()
		return out
	}
	next := func(what string, c <-chan event) event {
		select {
		case e := <-c:
			return e
		case <-time.After(3 * time.Minute):
			t.Fatalf("%s: nothing in three minutes", what)
			return event{}
		}
	}

	first := run("lse_KUEUE1", "sleep 20")
	if e := next("the first step", first); e.started.GetNode() != node || e.started.GetPodUid() == "" {
		t.Fatalf("the first step: %+v, want it started on %s", e, node)
	}
	second := run("lse_KUEUE2", "exit 3")
	select {
	case e := <-second:
		t.Fatalf("a second step did not wait for room: %+v", e)
	case <-time.After(8 * time.Second):
	}
	if j, err := cfg.client.BatchV1().Jobs(ns).Get(t.Context(), jobName("lse_KUEUE2"), metav1.GetOptions{}); err != nil || j.Spec.Suspend == nil || !*j.Spec.Suspend {
		t.Errorf("the waiting step's job is not suspended: %v", err)
	}
	if e := next("the first step's end", first); e.exited == nil || e.exited.GetCode() != 0 {
		t.Errorf("the first step: %+v", e)
	}
	if e := next("the second step", second); e.started == nil {
		t.Errorf("the second step, with room: %+v", e)
	}
	if e := next("the second step's end", second); e.exited.GetCode() != 3 {
		t.Errorf("the second step: %+v", e)
	}

	// Kueue takes the third one's room back, and then has room again.
	policy := func(p string) {
		out, err := exec.CommandContext(t.Context(), "kubectl", "patch", "clusterqueue", cluster, "--type=merge", //nolint:gosec // the job's own cluster
			"-p", `{"spec":{"stopPolicy":"`+p+`"}}`).CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl: %v\n%s", err, out)
		}
	}
	third := run("lse_KUEUE3", "trap 'exit 0' TERM; sleep 300 & wait")
	if e := next("the third step", third); e.started == nil {
		t.Fatalf("the third step: %+v", e)
	}
	policy("HoldAndDrain")
	e := next("the third step's end", third)
	policy("None")
	if e.err == nil && e.exited.GetCode() != 0 {
		t.Errorf("a step whose room was taken back: %+v", e)
	}
	time.Sleep(10 * time.Second) // Kueue would have started it again by now
	if _, err := cfg.client.BatchV1().Jobs(ns).Get(t.Context(), jobName("lse_KUEUE3"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("its job: %v, want it gone", err)
	}
	pods, err := cfg.client.CoreV1().Pods(ns).List(t.Context(), metav1.ListOptions{LabelSelector: labelJob})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods.Items {
		if strings.HasPrefix(p.Name, "dy-lse-kueue") && p.DeletionTimestamp == nil {
			t.Errorf("pod %s still runs", p.Name)
		}
	}
}

// A job whose runner is gone never runs its step: Kueue lets it start, its pod
// waits at the runner's gate, and the job ends in its time.
func TestIntegrationKueueAJobLeftBehindRunsNoStep(t *testing.T) {
	api, ns, local := os.Getenv(kubeAPIEnv), os.Getenv(kubeNamespaceEnv), os.Getenv(kueueLocalEnv)
	if api == "" || ns == "" || local == "" {
		t.Skip("no cluster with Kueue: " + kueueLocalEnv + " or another setting is not set")
	}
	cfg, err := configure(map[string]string{"api": api, "namespace": ns, "image": testImage, "nodes": "none",
		"queues": "builders=" + local, "step_keys": "none"}, ServiceAccount)
	if err != nil {
		t.Fatal(err)
	}
	job := jobFor(cfg, &runnerv1.RunRequest{LeaseId: "lse_KUEUE4", Machine: "builders", Argv: []string{"true"},
		Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 100}}, local)
	job.Spec.ActiveDeadlineSeconds = seconds(20 * time.Second)
	jobs := cfg.client.BatchV1().Jobs(ns)
	if _, err := jobs.Create(t.Context(), job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = (&step{cfg: cfg, job: job.Name}).remove(context.WithoutCancel(t.Context())) }()
	waited := false
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		pods, err := cfg.client.CoreV1().Pods(ns).List(t.Context(), metav1.ListOptions{LabelSelector: labelJob + "=" + job.Name})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pods.Items {
			waited = true
			if p.Spec.NodeName != "" || stepBegan(&p) {
				t.Fatalf("its pod is on node %q: %+v", p.Spec.NodeName, p.Status)
			}
		}
		j, err := jobs.Get(t.Context(), job.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(j.Status.Conditions, func(c batchv1.JobCondition) bool {
			return c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue && c.Reason == batchv1.JobReasonDeadlineExceeded
		}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job did not end: %+v", j.Status)
		}
	}
	if !waited {
		t.Error("the job ended with no pod: Kueue never let it start")
	}
}
