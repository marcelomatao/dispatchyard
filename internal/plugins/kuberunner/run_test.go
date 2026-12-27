package kuberunner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// kubeWorld is a runner served on a socket over a fake cluster.
type kubeWorld struct {
	server *Runner
	conn   *grpc.ClientConn
	client *fake.Clientset
	runner runnerv1.RunnerClient
	made   map[string]bool
}

func newKubeWorld(t *testing.T) *kubeWorld { t.Helper(); return newKubeWorldWith(t, stepsign.Unsigned) }

// newKubeWorldWith is newKubeWorld with the step_keys grant keys.
func newKubeWorldWith(t *testing.T, keys string) *kubeWorld {
	t.Helper()
	steps, err := stepsign.NewChecker(keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewClientset()
	r := New()
	r.pollEvery, r.startTimeout = 10*time.Millisecond, 5*time.Second
	r.cfg = &config{client: client, namespace: "steps", image: testImage, nodes: map[string]bool{"builder-1": true, "globex/globex-1": true},
		queues: map[string]string{"builders": "team-a", "globex/fast": "globex"}, steps: steps,
		floor: runner.Floor{MemoryBytes: runner.DefaultMinMemory, CPUMillis: runner.DefaultMinCPUMillis}}
	dir, err := os.MkdirTemp("", "dyk") // short, for a unix socket's path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx, filepath.Join(dir, "s"), r) }()
	t.Cleanup(func() { cancel(); <-served; r.Close() })
	// The first call would fail if made before the runner listens, which
	// is a moment after its socket's file is there.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if c, err := (&net.Dialer{}).DialContext(t.Context(), "unix", filepath.Join(dir, "s")); err == nil {
			_ = c.Close()
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	conn, err := grpc.NewClient("unix://"+filepath.Join(dir, "s"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &kubeWorld{conn: conn, client: client, runner: runnerv1.NewRunnerClient(conn), made: map[string]bool{}, server: r}
}

// ran is what a Run streamed.
type ran struct {
	unit    string
	pod     string
	node    string
	limited bool
	out     strings.Builder
	exited  *runnerv1.Exited
	err     error
}

// start runs a step of lease on builder-1 and returns what it streams
// once the run ends.
func (w *kubeWorld) start(t *testing.T, lease string, argv ...string) <-chan *ran {
	t.Helper()
	return w.startOn(t, "builder-1", lease, argv...)
}

// startOn is start on another machine or queue.
func (w *kubeWorld) startOn(t *testing.T, machine, lease string, argv ...string) <-chan *ran {
	t.Helper()
	done := make(chan *ran, 1)
	s, err := w.runner.Run(t.Context(), &runnerv1.RunRequest{LeaseId: lease, Machine: machine, Argv: argv,
		Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 500}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		out := &ran{}
		defer func() { done <- out }()
		for {
			e, err := s.Recv()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					out.err = err
				}
				return
			}
			out.unit += e.GetStarted().GetUnit()
			out.pod += e.GetStarted().GetPodUid()
			out.node += e.GetStarted().GetNode()
			out.limited = out.limited || e.GetStarted().GetMemoryLimited()
			out.out.Write(e.GetOutput().GetData())
			if e.GetExited() != nil {
				out.exited = e.GetExited()
			}
		}
	}()
	return done
}

// job waits for the job named name to be made.
func (w *kubeWorld) job(t *testing.T, name string) *batchv1.Job {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if j, err := w.client.BatchV1().Jobs("steps").Get(t.Context(), name, metav1.GetOptions{}); err == nil {
			return j
		}
	}
	t.Fatalf("no job %s", name)
	return nil
}

// pod makes the job's pod as the job controller would, in status st.
func (w *kubeWorld) pod(t *testing.T, job string, st corev1.PodStatus) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job + "-x1", Namespace: "steps", Labels: map[string]string{labelJob: job},
		UID: testPodUID},
		Status: st}
	// The test's own reads would look like the runner's: it keeps what it
	// made instead.
	if w.made[p.Name] {
		if _, err := w.client.CoreV1().Pods("steps").UpdateStatus(t.Context(), p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	w.made[p.Name] = true
	if _, err := w.client.CoreV1().Pods("steps").Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// testPodUID is the uid the cluster gives the test's pods.
const testPodUID = "3f6c1a2b-9d4e-4f5a-8b7c-0d1e2f3a4b5c"

// jobA1 is lease lse_A1's job.
var jobA1 = jobName("lse_A1")

// running waits until the runner has seen the step's pod run: it then
// reads the pod by name.
func (w *kubeWorld) running(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		for _, a := range w.client.Actions() {
			if a.GetVerb() == "get" && a.GetResource().Resource == "pods" {
				return
			}
		}
	}
	t.Fatal("the runner never saw the pod run")
}

func terminated(code int32, reason string) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: container,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason}}}}}
}

func wait(t *testing.T, c <-chan *ran) *ran {
	t.Helper()
	select {
	case r := <-c:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end")
		return nil
	}
}

// A step runs as a job; its log streams, its exit code ends the stream,
// and its job is removed.
func TestRunRunsAStepAsAJobOnItsNode(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "make", "check")
	w.job(t, jobA1)
	w.pod(t, jobA1, runningStatus())
	w.running(t)
	w.pod(t, jobA1, terminated(3, "Error"))
	r := wait(t, done)
	if r.err != nil || r.unit != "job/"+jobA1 || r.pod != testPodUID || r.out.String() != "fake logs" || r.exited.GetCode() != 3 {
		t.Errorf("ran %+v, %q, %v", r, r.out.String(), r.exited)
	}
	if _, err := w.client.BatchV1().Jobs("steps").Get(t.Context(), jobA1, metav1.GetOptions{}); err == nil {
		t.Error("the job is still there after its step ended")
	}
}

// A step whose image cannot be had ends at once, and its job is removed.
func TestRunEndsAStepThatCannotStart(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	w.pod(t, jobA1, corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
		Name: container, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}})
	if r := wait(t, done); status.Code(r.err) != codes.FailedPrecondition || !strings.Contains(r.err.Error(), "ImagePullBackOff") {
		t.Errorf("a step whose image cannot be pulled: %v", r.err)
	}
	if _, err := w.client.BatchV1().Jobs("steps").Get(t.Context(), jobA1, metav1.GetOptions{}); err == nil {
		t.Error("the job is still there")
	}
}

// Stop deletes the step's pod with the grace, after keeping its job from
// making another; a killed step is told apart from one that failed.
func TestStopDeletesThePodWithTheGrace(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "sleep", "60")
	w.job(t, jobA1)
	w.pod(t, jobA1, runningStatus())
	w.running(t)
	second, err := w.runner.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Machine: "builder-1", Argv: []string{"x"}})
	if err == nil {
		_, err = second.Recv()
	}
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("a second step under the lease: %v, want AlreadyExists", err)
	}
	if _, err := w.runner.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1", Grace: durationpb.New(12 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	r := wait(t, done)
	if r.err != nil || r.exited.GetCode() != -1 || r.exited.GetSignal() != "TERM" {
		t.Errorf("a stopped step: %v, %v", r.err, r.exited)
	}
	var grace int64 = -1
	var orphaned bool
	for _, a := range w.client.Actions() {
		d, ok := a.(k8stesting.DeleteActionImpl)
		if !ok {
			continue
		}
		if d.GetResource().Resource == "pods" && d.DeleteOptions.GracePeriodSeconds != nil {
			grace = *d.DeleteOptions.GracePeriodSeconds
		}
		if d.GetResource().Resource == "jobs" && d.DeleteOptions.PropagationPolicy != nil &&
			*d.DeleteOptions.PropagationPolicy == metav1.DeletePropagationOrphan {
			orphaned = true
		}
	}
	if grace != 12 || !orphaned {
		t.Errorf("the pod deleted with grace %d, the job first: %v; want 12 and true", grace, orphaned)
	}
}

func TestExitedTellsAKillFromAFailure(t *testing.T) {
	s := &step{}
	pod := func(st corev1.PodStatus) *corev1.Pod { return &corev1.Pod{Status: st} }
	for _, c := range []struct {
		stopped, reason string
		code            int32
		want            *runnerv1.Exited
	}{
		{"", "Error", 137, &runnerv1.Exited{Code: 137}},
		{"TERM", "Error", 137, &runnerv1.Exited{Code: -1, Signal: "KILL"}},
		{"TERM", "Error", 143, &runnerv1.Exited{Code: -1, Signal: "TERM"}},
		{"", "OOMKilled", 137, &runnerv1.Exited{Code: -1, Signal: "KILL"}},
		{"", "Completed", 0, &runnerv1.Exited{}},
	} {
		s.stopped = c.stopped
		got := s.exited(pod(terminated(c.code, c.reason)))
		if got.GetCode() != c.want.GetCode() || got.GetSignal() != c.want.GetSignal() {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if s.exited(pod(runningStatus())) != nil {
		t.Error("a running step has exited")
	}
}

// A step's pod asks for the runner's floor when the broker asks for less.
func TestRunAsksForAtLeastItsFloor(t *testing.T) {
	w := newKubeWorld(t)
	if _, err := w.runner.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Machine: "builder-1", Argv: []string{"x"},
		Caps: &runnerv1.Caps{MemoryHighBytes: 1, CpuMillis: 1}}); err != nil {
		t.Fatal(err)
	}
	res := w.job(t, jobA1).Spec.Template.Spec.Containers[0].Resources
	if m, c := res.Requests.Memory().Value(), res.Limits.Cpu().MilliValue(); m != 64<<20 || c != 100 {
		t.Errorf("memory %d and cpu %d, want the floor", m, c)
	}
}

// A lease on a node the grants do not name is refused before anything
// is made.
func TestRunRefusesANodeNotGranted(t *testing.T) {
	w := newKubeWorld(t)
	for name, r := range map[string]*runnerv1.RunRequest{
		"a node not granted":              {Machine: "control-plane"},
		"another customer's node":         {Machine: "globex-1", Customer: "acme"},
		"a name that spells its owner":    {Machine: "globex/globex-1", Customer: "acme"},
		"a customer's from an old broker": {Machine: "globex-1"},
	} {
		r.LeaseId, r.Argv = "lse_A1", []string{"x"}
		s, err := w.runner.Run(t.Context(), r)
		if err == nil {
			_, err = s.Recv()
		}
		if status.Code(err) != codes.NotFound {
			t.Errorf("%s: %v, want NotFound", name, err)
		}
	}
	if len(w.client.Actions()) != 0 {
		t.Errorf("the cluster was asked %v", w.client.Actions())
	}
}

// With step keys granted, a step that no agent signed makes no job; one that
// an agent signed gets as far as its job.
func TestRunRefusesAStepNoAgentSigned(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := newKubeWorldWith(t, "acme="+plugins.PublicKeyText(pub))
	req := &runnerv1.RunRequest{LeaseId: "lse_A1", Customer: "acme", Machine: "builder-1", Argv: []string{"make"}}
	s, err := w.runner.Run(t.Context(), req)
	if err == nil {
		_, err = s.Recv()
	}
	contract.SignedOnly(t, w.conn, "acme", "builder-1", key)
	if status.Code(err) != codes.PermissionDenied || len(w.client.Actions()) != 0 {
		t.Errorf("unsigned: %v, want PermissionDenied; the cluster was asked %v", err, w.client.Actions())
	}
	sig := stepsign.Sign(key, stepsign.Step{Lease: req.GetLeaseId(), Machine: req.GetMachine(), Argv: req.GetArgv()}, time.Now())
	req.Signature = &runnerv1.StepSignature{SignedAtUnixNano: sig.At.UnixNano(), Ed25519: sig.Sig}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := w.runner.Run(ctx, req); err != nil {
		t.Fatal(err)
	}
	w.job(t, jobA1)
}

// Two brokers have a runner each: a signature that one of them marked as used
// starts nothing through the other.
func TestASignatureMarkedByAnotherRunnerIsRefused(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := newKubeWorldWith(t, "acme="+plugins.PublicKeyText(pub))
	sig := stepsign.Sign(key, stepsign.Step{Lease: "lse_A1", Machine: "builder-1", Argv: []string{"make"}}, time.Now())
	another := &config{client: w.client, namespace: "steps", image: testImage}
	if err := another.keepMark(t.Context(), sig.Mark()); err != nil {
		t.Fatal(err)
	}
	s, err := w.runner.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Customer: "acme", Machine: "builder-1", Argv: []string{"make"},
		Signature: &runnerv1.StepSignature{SignedAtUnixNano: sig.At.UnixNano(), Ed25519: sig.Sig}})
	if err == nil {
		_, err = s.Recv()
	}
	jobs, lerr := w.client.BatchV1().Jobs("steps").List(t.Context(), metav1.ListOptions{})
	if status.Code(err) != codes.PermissionDenied || lerr != nil || len(jobs.Items) != 1 {
		t.Fatalf("%v, want PermissionDenied; %d jobs, want the mark alone", err, len(jobs.Items))
	}
	// The mark asks for no pod, and outlasts the signature.
	if j := jobs.Items[0].Spec; *j.Completions != 0 || *j.Parallelism != 0 ||
		time.Duration(*j.TTLSecondsAfterFinished)*time.Second < stepsign.MarkFor {
		t.Errorf("the mark's job: %+v", j)
	}
}

// A pod that ends with no word from its step, as an evicted one does,
// ends the run, rather than being waited on for ever.
func TestRunEndsWithAPodThatEndedWithoutItsStep(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	w.pod(t, jobA1, runningStatus())
	w.running(t)
	w.pod(t, jobA1, corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "the node was low on memory"})
	if r := wait(t, done); status.Code(r.err) != codes.Unavailable || !strings.Contains(r.err.Error(), "Evicted") {
		t.Errorf("an evicted pod: %v", r.err)
	}
}

// A job the server may have made though its call failed is deleted.
func TestAJobWhoseMakingFailedIsDeleted(t *testing.T) {
	w := newKubeWorld(t)
	w.client.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the call timed out")
	})
	if r := wait(t, w.start(t, "lse_A1", "make")); status.Code(r.err) != codes.Unavailable {
		t.Errorf("a job that could not be made: %v", r.err)
	}
	deleted := false
	for _, a := range w.client.Actions() {
		deleted = deleted || a.GetVerb() == "delete" && a.GetResource().Resource == "jobs"
	}
	if !deleted {
		t.Error("the job that may have been made was not deleted")
	}
}

// runningStatus is a pod's status while its step runs.
func runningStatus() corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: container,
		State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}
}

// podGrace is the grace the runner last deleted a pod with, or -1.
func (w *kubeWorld) podGrace() int64 {
	grace := int64(-1)
	for _, a := range w.client.Actions() {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok && d.GetResource().Resource == "pods" &&
			d.DeleteOptions.GracePeriodSeconds != nil {
			grace = *d.DeleteOptions.GracePeriodSeconds
		}
	}
	return grace
}

// listed waits until the runner has listed the job's pods n times.
func (w *kubeWorld) listed(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		seen := 0
		for _, a := range w.client.Actions() {
			if a.GetVerb() == "list" && a.GetResource().Resource == "pods" {
				seen++
			}
		}
		if seen >= n {
			return
		}
	}
	t.Fatal("the runner never looked for the pod")
}

// A grace shorter than a runner's least is the least: the step has time to
// save its work, however little the broker asks for.
func TestAShortGraceIsTheLeastOne(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "sleep", "60")
	w.job(t, jobA1)
	w.pod(t, jobA1, runningStatus())
	w.running(t)
	if _, err := w.runner.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1", Grace: durationpb.New(300 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	wait(t, done)
	if g := w.podGrace(); g != 10 {
		t.Errorf("the pod was deleted with grace %d, want 10", g)
	}
}

// A step stopped before it begins never says it started, and its pod,
// made by then, is deleted with the grace.
func TestAStepStoppedBeforeItBeginsHasItsPodDeleted(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	w.pod(t, jobA1, corev1.PodStatus{Phase: corev1.PodPending})
	w.listed(t, 2)
	if _, err := w.runner.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1", Grace: durationpb.New(13 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	r := wait(t, done)
	if r.err != nil || r.unit != "" || r.exited.GetSignal() != "TERM" {
		t.Errorf("a step stopped before it began: %+v, %v", r, r.exited)
	}
	if g := w.podGrace(); g != 13 {
		t.Errorf("its pod was deleted with grace %d, want 13", g)
	}
}

// A pod the kubelet refused before its step began ends the run with no
// Started, saying why, and nothing of the kubelet's own words.
func TestAPodRefusedBeforeItsStepBeganNeverStarted(t *testing.T) {
	w := newKubeWorld(t)
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	w.pod(t, jobA1, corev1.PodStatus{Phase: corev1.PodFailed, Reason: "OutOfcpu", Message: "node builder-1.internal has no cpu"})
	r := wait(t, done)
	if status.Code(r.err) != codes.FailedPrecondition || r.unit != "" || !strings.Contains(r.err.Error(), "OutOfcpu") ||
		strings.Contains(r.err.Error(), "builder-1.internal") {
		t.Errorf("a refused pod: %v, started %q", r.err, r.unit)
	}
}

// One failed answer from the cluster does not end a running step.
func TestOneFailedAnswerDoesNotEndAStep(t *testing.T) {
	w := newKubeWorld(t)
	var failed atomic.Bool
	w.client.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed.CompareAndSwap(false, true) {
			return true, nil, errors.New("the control plane is restarting at https://10.96.0.1:443")
		}
		return false, nil, nil
	})
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	w.pod(t, jobA1, runningStatus())
	w.running(t)
	w.pod(t, jobA1, terminated(0, "Completed"))
	if r := wait(t, done); r.err != nil || r.exited.GetCode() != 0 || !failed.Load() {
		t.Errorf("a step through one failed answer: %v, %v; failed %v", r.err, r.exited, failed.Load())
	}
}

// A pod an earlier run of the lease left, still going away, is not the
// new run's: the new run's pod is the one its own job made.
func TestARunTakesOnlyItsOwnJobsPod(t *testing.T) {
	w := newKubeWorld(t)
	w.client.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		j := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		j.UID = "new-job"
		return false, nil, nil
	})
	old := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: jobA1 + "-a-old", Namespace: "steps", UID: "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
		Labels: map[string]string{labelJob: jobA1, labelJobUID: "old-job"}}, Status: runningStatus()}
	if _, err := w.client.CoreV1().Pods("steps").Create(t.Context(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	done := w.start(t, "lse_A1", "make")
	w.job(t, jobA1)
	mine := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: jobA1 + "-z-new", Namespace: "steps", UID: testPodUID,
		Labels: map[string]string{labelJob: jobA1, labelJobUID: "new-job"}}, Status: terminated(0, "Completed")}
	if _, err := w.client.CoreV1().Pods("steps").Create(t.Context(), mine, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, done); r.err != nil || r.pod != testPodUID || r.exited.GetCode() != 0 {
		t.Errorf("ran %+v, %v, pod %q; want the new job's pod", r.err, r.exited, r.pod)
	}
}
