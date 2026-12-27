package kuberunner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

func TestParseQueues(t *testing.T) {
	got, err := parseQueues("builders=team-a\nacme/fast=team-b", map[string]bool{"builder-1": true})
	if err != nil || len(got) != 2 || got["builders"] != "team-a" || got["acme/fast"] != "team-b" {
		t.Errorf("queues = %v, %v", got, err)
	}
	for _, bad := range []string{"builders", "=team-a", "builders=", "builders=Team A", "builders=a/b", "a/b/c=q", "builders=a builders=b", "builders=default", "acme/builders=default", "builder-1=team-a"} {
		if got, err := parseQueues(bad, map[string]bool{"builder-1": true}); err == nil {
			t.Errorf("queues %q = %v", bad, got)
		}
	}
}

func TestARunnerServesNodesOrQueues(t *testing.T) {
	sa := t.TempDir()
	for f, body := range map[string][]byte{"token": []byte("a-token"), "ca.crt": testCA(t)} {
		if err := os.WriteFile(filepath.Join(sa, f), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g := map[string]string{"api": "https://kubernetes.default.svc", "namespace": "steps", "image": testImage, "step_keys": "none", "nodes": "none"}
	if _, err := configure(g, sa); err == nil {
		t.Error("configured with nowhere to run steps")
	}
	g["queues"] = "builders=team-a"
	if c, err := configure(g, sa); err != nil || len(c.nodes) != 0 || c.queues["builders"] != "team-a" {
		t.Errorf("queues alone: %v", err)
	}
	g["queues"] = "builders"
	if _, err := configure(g, sa); err == nil {
		t.Error("configured with a queue of no name")
	}
}

// startQueued starts lease lse_A1's step in the queue builders and waits for its job.
func (w *kubeWorld) startQueued(t *testing.T) <-chan *ran {
	t.Helper()
	done := w.startOn(t, "builders", "lse_A1", "make")
	w.job(t, jobA1)
	return done
}

// podOn makes the job's pod as Kueue's admission and the scheduler would,
// on node, or changes it to st.
func (w *kubeWorld) podOn(t *testing.T, node string, st corev1.PodStatus) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: jobA1 + "-x1", Namespace: "steps", Labels: map[string]string{labelJob: jobA1}, UID: testPodUID},
		Spec: corev1.PodSpec{NodeName: node, SchedulingGates: []corev1.PodSchedulingGate{{Name: gateRun}, {Name: "example.com/other"}}}, Status: st}
	if _, err := w.client.CoreV1().Pods("steps").Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// deletedJob reports whether the job was deleted, and whether that was with
// its pod left alone.
func (w *kubeWorld) deletedJob() (deleted, orphaned bool) {
	for _, a := range w.client.Actions() {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok && d.GetResource().Resource == "jobs" {
			deleted = true
			orphaned = orphaned || d.DeleteOptions.PropagationPolicy != nil && *d.DeleteOptions.PropagationPolicy == metav1.DeletePropagationOrphan
		}
	}
	return deleted, orphaned
}

// A step for a queue is a job that is made suspended, in Kueue's local queue
// and with no node of its own; once Kueue lets it start, it runs as any other,
// and the runner says on which node.
func TestAQueuedStepWaitsForKueue(t *testing.T) {
	w := newKubeWorld(t)
	done := w.startQueued(t)
	j := w.job(t, jobA1)
	if j.Labels[labelQueue] != "team-a" || j.Spec.Suspend == nil || !*j.Spec.Suspend || j.Spec.Template.Spec.Affinity != nil {
		t.Errorf("the queue %q, suspended %v, the affinity %v", j.Labels[labelQueue], j.Spec.Suspend, j.Spec.Template.Spec.Affinity)
	}
	if g := j.Spec.Template.Spec.SchedulingGates; len(g) != 1 || g[0].Name != gateRun || *j.Spec.ActiveDeadlineSeconds != 600 {
		t.Errorf("the gates %v, and %d seconds to begin", g, *j.Spec.ActiveDeadlineSeconds)
	}
	if res := j.Spec.Template.Spec.Containers[0].Resources; res.Limits.Memory().Value() != 64<<20 || res.Requests.Memory().Value() != 64<<20 {
		t.Errorf("its memory: %v, want the lease's as its request and its limit", res)
	}
	if j.Spec.Template.Labels[labelQueue] != "" {
		t.Error("the pod names a queue too: Kueue would queue it by itself")
	}
	select {
	case r := <-done:
		t.Fatalf("the run ended while its step waited: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	w.podOn(t, "pool-7", runningStatus())
	w.running(t)
	w.made[jobA1+"-x1"] = true
	w.pod(t, jobA1, terminated(0, "Completed"))
	r := wait(t, done)
	if r.err != nil || r.pod != testPodUID || r.node != "pool-7" || !r.limited || r.exited.GetCode() != 0 {
		t.Errorf("ran %+v, %v", r, r.exited)
	}
	if deleted, _ := w.deletedJob(); !deleted {
		t.Error("the job is still there")
	}
}

// letBegin waits until the runner has taken its gate off the pod, and no other
// gate, having given the job the time its step may take.
func (w *kubeWorld) letBegin(t *testing.T) {
	t.Helper()
	pods := corev1.SchemeGroupVersion.WithResource("pods")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		o, err := w.client.Tracker().Get(pods, "steps", jobA1+"-x1")
		if err != nil {
			t.Fatal(err)
		}
		if g := o.(*corev1.Pod).Spec.SchedulingGates; len(g) == 1 && g[0].Name == "example.com/other" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the pod still has the gates %v", g)
		}
	}
	if j := w.job(t, jobA1); *j.Spec.ActiveDeadlineSeconds != 7*24*3600 {
		t.Errorf("the job has %d seconds", *j.Spec.ActiveDeadlineSeconds)
	}
}

// patched counts what the runner patched in the cluster.
func (w *kubeWorld) patched() int {
	n := 0
	for _, a := range w.client.Actions() {
		if a.GetVerb() == "patch" {
			n++
		}
	}
	return n
}

// The pod of a queued step waits at the runner's gate; only the first pod is
// let through, so what Kueue does while the runner cannot read the job's pods
// never runs the step twice.
func TestAQueuedStepBeginsOnceTheRunnerLetsIt(t *testing.T) {
	w := newKubeWorld(t)
	var unread atomic.Bool
	unread.Store(true)
	w.client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if unread.Load() {
			return true, nil, errors.New("the control plane is restarting")
		}
		return false, nil, nil
	})
	done := w.startQueued(t)
	// A pod comes and goes unseen: its step never began.
	w.podOn(t, "", corev1.PodStatus{Phase: corev1.PodPending})
	w.listed(t, 3)
	if n := w.patched(); n != 0 {
		t.Errorf("%d patches with no pod read", n)
	}
	if err := w.client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "steps", jobA1+"-x1"); err != nil {
		t.Fatal(err)
	}
	w.podOn(t, "", corev1.PodStatus{Phase: corev1.PodPending})
	unread.Store(false)
	w.letBegin(t)
	w.made[jobA1+"-x1"] = true
	w.pod(t, jobA1, terminated(0, "Completed"))
	if r := wait(t, done); r.err != nil || r.exited.GetCode() != 0 {
		t.Errorf("ran %+v", r)
	}
}

// A step whose gate the runner may not take off says so.
func TestAQueuedStepNeedsTheRightToPatch(t *testing.T) {
	w := newKubeWorld(t)
	w.client.PrependReactor("patch", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", nil)
	})
	done := w.startQueued(t)
	w.podOn(t, "", corev1.PodStatus{Phase: corev1.PodPending})
	if r := wait(t, done); status.Code(r.err) != codes.FailedPrecondition || !strings.Contains(r.err.Error(), "patch") {
		t.Errorf("ran %+v", r)
	}
}

// failDeletes has the cluster refuse to delete jobs until the returned
// function is called.
func (w *kubeWorld) failDeletes() (mend func()) {
	var mended atomic.Bool
	w.client.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		if mended.Load() {
			return false, nil, nil
		}
		return true, nil, errors.New("the control plane is restarting")
	})
	return func() { mended.Store(true) }
}

// jobGone waits until the job is deleted.
func (w *kubeWorld) jobGone(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := w.client.BatchV1().Jobs("steps").Get(t.Context(), jobA1, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return
		}
	}
	t.Fatal("the job is still there")
}

// A stopped step whose job cannot be deleted has ended only if it was never
// let begin. Either way the runner goes on until the job is gone.
func TestAJobThatCannotBeDeletedIsDeletedLater(t *testing.T) {
	for _, begun := range []bool{false, true} {
		w := newKubeWorld(t)
		mend := w.failDeletes()
		done := w.startQueued(t)
		if begun {
			w.podOn(t, "", corev1.PodStatus{Phase: corev1.PodPending})
			w.letBegin(t)
		}
		if _, err := w.runner.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1"}); err != nil {
			t.Fatal(err)
		}
		r := wait(t, done)
		if begun && (status.Code(r.err) != codes.Unavailable || r.exited != nil || !strings.Contains(r.err.Error(), "may still run")) {
			t.Errorf("a step let begin: %+v, %v", r, r.exited)
		}
		if !begun && (r.err != nil || r.exited.GetSignal() != "TERM") {
			t.Errorf("a step never let begin: %+v, %v", r, r.exited)
		}
		w.job(t, jobA1)
		again, err := w.runner.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Machine: "builders", Argv: []string{"make"}})
		if err == nil {
			_, err = again.Recv()
		}
		if status.Code(err) != codes.AlreadyExists {
			t.Errorf("another run of the lease: %v, want AlreadyExists", err)
		}
		mend()
		w.jobGone(t)
	}
}

// A runner that is closed no longer waits for a job to go.
func TestCloseEndsTheDeleting(t *testing.T) {
	w := newKubeWorld(t)
	w.failDeletes()
	w.server.queueTimeout = 10 * time.Millisecond
	if r := wait(t, w.startQueued(t)); status.Code(r.err) != codes.DeadlineExceeded {
		t.Fatalf("ran %+v", r)
	}
	closed := make(chan struct{})
	s := New()
	s.pollEvery = time.Hour
	s.keepRemoving(t.Context(), &step{cfg: w.server.cfg, job: jobA1})
	go func() { s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close still waits")
	}
}

// A step stopped while it waits never starts: its job is deleted.
func TestAQueuedStepIsStoppedWhileItWaits(t *testing.T) {
	w := newKubeWorld(t)
	done := w.startQueued(t)
	if _, err := w.runner.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1"}); err != nil {
		t.Fatal(err)
	}
	r := wait(t, done)
	if deleted, _ := w.deletedJob(); !deleted || r.err != nil || r.unit != "" || r.exited.GetSignal() != "TERM" {
		t.Errorf("deleted %v; ran %+v, %v", deleted, r, r.exited)
	}
}

// A step that no room comes for ends in time, and its job goes.
func TestAQueuedStepDoesNotWaitForEver(t *testing.T) {
	w := newKubeWorld(t)
	w.server.queueTimeout = 50 * time.Millisecond
	r := wait(t, w.startQueued(t))
	if deleted, _ := w.deletedJob(); !deleted || status.Code(r.err) != codes.DeadlineExceeded {
		t.Errorf("deleted %v: %v", deleted, r.err)
	}
}

// Kueue takes the room of a running step back by deleting its pod, and would
// start the job again later: the step runs once, so its job goes with it.
func TestAStepWhoseRoomKueueTookBackIsNotRunAgain(t *testing.T) {
	w := newKubeWorld(t)
	done := w.startQueued(t)
	w.podOn(t, "pool-7", runningStatus())
	w.running(t)
	now := metav1.Now()
	going := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: jobA1 + "-x1", Namespace: "steps", Labels: map[string]string{labelJob: jobA1},
		UID: testPodUID, DeletionTimestamp: &now, Finalizers: []string{"batch.kubernetes.io/job-tracking"}}, Status: runningStatus()}
	if err := w.client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), going, "steps"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, orphaned := w.deletedJob(); orphaned {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the job may still make another pod")
		}
	}
	if err := w.client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "steps", jobA1+"-x1"); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, done); status.Code(r.err) != codes.Unavailable || r.exited != nil {
		t.Errorf("ran %+v", r)
	}
}

// A pod that went away before the runner saw its step begin may have run
// it: the step does not wait for another.
func TestAQueuedStepWhosePodVanishedIsNotRunAgain(t *testing.T) {
	w := newKubeWorld(t)
	done := w.startQueued(t)
	w.podOn(t, "pool-7", corev1.PodStatus{Phase: corev1.PodPending})
	for n := 0; n < 2; time.Sleep(time.Millisecond) {
		n = 0
		for _, a := range w.client.Actions() {
			if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
				n = 1
			} else if n == 1 && a.GetVerb() == "list" && a.GetResource().Resource == "pods" {
				n = 2
				break
			}
		}
	}
	if err := w.client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "steps", jobA1+"-x1"); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, done); status.Code(r.err) != codes.Unavailable || !strings.Contains(r.err.Error(), "took its room back") {
		t.Errorf("ran %+v", r)
	}
}
