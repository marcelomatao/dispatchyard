package kuberunner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stesting "k8s.io/client-go/testing"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

func TestParseQueues(t *testing.T) {
	got, err := parseQueues("builders=team-a\nacme/fast=team-b", map[string]bool{"builder-1": true})
	if err != nil || len(got) != 2 || got["builders"] != "team-a" || got["acme/fast"] != "team-b" {
		t.Errorf("queues = %v, %v", got, err)
	}
	for _, bad := range []string{"builders", "=team-a", "builders=", "builders=Team A", "builders=a/b", "a/b/c=q", "builders=a builders=b", "builder-1=team-a"} {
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
		Spec: corev1.PodSpec{NodeName: node}, Status: st}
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
	if r.err != nil || r.pod != testPodUID || r.node != "pool-7" || r.exited.GetCode() != 0 {
		t.Errorf("ran %+v, %v", r, r.exited)
	}
	if deleted, _ := w.deletedJob(); !deleted {
		t.Error("the job is still there")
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
