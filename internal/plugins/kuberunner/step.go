package kuberunner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

// logsGrace is how long the step's log may run on once its pod ended.
const logsGrace = 5 * time.Second

// maxGrace bounds the grace a stop gives a step.
const maxGrace = time.Hour

// cannotStart are the reasons a container waits that no wait mends.
var cannotStart = map[string]bool{
	"ImagePullBackOff": true, "InvalidImageName": true, "ErrImageNeverPull": true,
	"CreateContainerConfigError": true, "CreateContainerError": true,
}

// step is one step running as a job.
type step struct {
	cfg *config
	job string
	// jobUID is the uid the cluster gave this run's job: a pod an earlier
	// run's job of the same name left, still going away, is not this one's.
	jobUID string
	// queued says that the job waits in a queue of Kueue, for queueTimeout at
	// most, and that Kueue may take its room back.
	queued       bool
	queueTimeout time.Duration
	// mayRun says that the step may run with nothing more from the runner: a
	// queued one's pod is held by gateRun until letRun.
	mayRun                  bool
	stream                  grpc.ServerStreamingServer[runnerv1.RunEvent]
	pollEvery, startTimeout time.Duration
	sendMu                  sync.Mutex
	// stopped is the signal the step was asked to end with, if it was.
	stopped string
}

// run waits for the step's pod to start, streams its log, and ends with
// how it ended. Asked to stop, or when the call is cancelled, it deletes
// the pod with the grace, which the kubelet gives the step before it
// kills it.
func (s *step) run(ctx context.Context, stop <-chan time.Duration) error {
	pod, at, err := s.started(ctx, stop)
	if err != nil {
		return err
	}
	if pod == "" {
		if err := s.remove(context.WithoutCancel(ctx)); err != nil && s.mayRun {
			return status.Errorf(codes.Unavailable, "kuberunner: job %s could not be deleted yet, so its step may still run", s.job)
		}
		return s.send(exitedEvent(&runnerv1.Exited{Code: -1, Signal: s.stopped}))
	}
	if err := s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: "job/" + s.job,
		PodUid: at.uid, Node: at.node, MemoryLimited: s.queued}}}); err != nil {
		return err
	}
	logs, stopLogs := context.WithCancel(context.WithoutCancel(ctx))
	defer stopLogs()
	var copying sync.WaitGroup
	copying.Go(func() { s.copyLog(logs, pod) })
	e, err := s.ended(ctx, pod, stop)
	if err != nil {
		// Nothing is sent once the call has ended.
		stopLogs()
		copying.Wait()
		return err
	}
	finished := make(chan struct{})
	go func() { copying.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(logsGrace):
		stopLogs()
		<-finished
	}
	return s.send(exitedEvent(e))
}

// place is a pod's uid, and the node it is on when a queue's scheduler picked
// it.
type place struct{ uid, node string }

func (s *step) placeOf(p *corev1.Pod) place {
	at := place{uid: string(p.UID)}
	if s.queued {
		at.node = p.Spec.NodeName
	}
	return at
}

// started returns the name and place of the step's pod once its step runs or
// ended, or "" when the step was stopped before; a pod made by then is
// deleted, with the stop's grace. A step in a queue has its whole time to
// start from when the queue let it.
func (s *step) started(ctx context.Context, stop <-chan time.Duration) (name string, at place, err error) {
	tick := time.NewTicker(s.pollEvery)
	defer tick.Stop()
	limit := s.startTimeout
	if s.queued {
		limit = s.queueTimeout
	}
	deadline := time.After(limit)
	var failing, refused failures
	var made string
	for {
		p, err := s.pod(ctx)
		switch {
		case err != nil && !apierrors.IsNotFound(err):
			logf(err, "read job %s's pod", s.job)
			if failing.over() {
				return "", place{}, status.Errorf(codes.Unavailable, "kuberunner: the cluster did not answer for job %s", s.job)
			}
		default:
			failing = failures{}
		}
		if gone := apierrors.IsNotFound(err) || p != nil && p.Name != made; s.queued && made != "" && gone {
			// Kueue took its room back. The step may have begun since the last
			// look, and it runs once: it does not wait for room again.
			return "", place{}, status.Errorf(codes.Unavailable, "kuberunner: job %s's pod is gone; its queue took its room back, "+
				"and its step may have begun", s.job)
		}
		if p != nil {
			if s.queued && made == "" {
				limit = s.startTimeout
				deadline = time.After(limit)
			}
			made = p.Name
			if err := s.letRun(ctx, p); apierrors.IsForbidden(err) {
				logf(err, "let job %s's step begin", s.job)
				return "", place{}, status.Errorf(codes.FailedPrecondition, "kuberunner: the service account may not patch jobs and pods in "+
					"namespace %s, which steps in queues need, as docs/kubernetes-runner.md shows", s.cfg.namespace)
			} else if err != nil && !apierrors.IsNotFound(err) {
				logf(err, "let job %s's step begin", s.job)
				if refused.over() {
					return "", place{}, status.Errorf(codes.Unavailable, "kuberunner: the cluster did not let job %s's step begin", s.job)
				}
			}
			if stepBegan(p) {
				return p.Name, s.placeOf(p), nil
			}
			if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
				logf(fmt.Errorf("%s %s", p.Status.Reason, p.Status.Message), "job %s's pod ended before its step began", s.job)
				return "", place{}, status.Errorf(codes.FailedPrecondition, "kuberunner: job %s's pod ended before its step began: %s", s.job, p.Status.Reason)
			}
			for _, c := range p.Status.ContainerStatuses {
				if w := c.State.Waiting; w != nil && cannotStart[w.Reason] {
					logf(fmt.Errorf("%s", w.Message), "job %s cannot start", s.job)
					return "", place{}, status.Errorf(codes.FailedPrecondition, "kuberunner: job %s cannot start: %s", s.job, w.Reason)
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", place{}, ctx.Err()
		case grace := <-stop:
			if made != "" {
				// It may begin before the delete reaches it: the kubelet
				// then gives it the grace.
				s.stop(ctx, made, grace)
			}
			s.stopped = "TERM"
			return "", place{}, nil
		case <-deadline:
			return "", place{}, status.Errorf(codes.DeadlineExceeded, "kuberunner: job %s did not start within %v", s.job, limit)
		case <-tick.C:
		}
	}
}

// letRun lets the step of a queued job begin in p, the first pod its job made:
// it gives the job the time that its step may take, and takes gateRun off p.
// Any other pod that Kueue has the job make later keeps the gate.
func (s *step) letRun(ctx context.Context, p *corev1.Pod) error {
	gated := slices.ContainsFunc(p.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool { return g.Name == gateRun })
	if !gated || p.DeletionTimestamp != nil {
		s.mayRun = s.mayRun || !gated
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	longer := fmt.Appendf(nil, `{"spec":{"activeDeadlineSeconds":%d}}`, *seconds(queuedRun))
	if _, err := s.cfg.client.BatchV1().Jobs(s.cfg.namespace).Patch(ctx, s.job, types.MergePatchType, longer, metav1.PatchOptions{}); err != nil {
		return err
	}
	s.mayRun = true // also when the answer is lost
	open := []byte(`{"spec":{"schedulingGates":[{"$patch":"delete","name":"` + gateRun + `"}]}}`)
	_, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).Patch(ctx, p.Name, types.StrategicMergePatchType, open, metav1.PatchOptions{})
	return err
}

// stepBegan reports whether p's step container runs or ran.
func stepBegan(p *corev1.Pod) bool {
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == container && (c.State.Running != nil || c.State.Terminated != nil) {
			return true
		}
	}
	return false
}

// failures counts the cluster's failed answers in a row: a step is not
// given up on for one.
type failures struct{ since time.Time }

// over records one more failure, and reports whether they have gone on
// for longer than twice an API call's timeout.
func (f *failures) over() bool {
	if f.since.IsZero() {
		f.since = time.Now()
	}
	return time.Since(f.since) > 2*apiTimeout
}

// selector is the label that this run's pods have.
func (s *step) selector() string {
	if s.jobUID != "" {
		return labelJobUID + "=" + s.jobUID
	}
	return labelJob + "=" + s.job
}

// pod is the step's pod, or a NotFound error while there is none.
func (s *step) pod(ctx context.Context) (*corev1.Pod, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	list, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).List(ctx, metav1.ListOptions{LabelSelector: s.selector()})
	if err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, apierrors.NewNotFound(corev1.Resource("pods"), s.job)
	}
	return &list.Items[0], nil
}

// ended waits for pod's step to end and says how it did.
func (s *step) ended(ctx context.Context, pod string, stop <-chan time.Duration) (*runnerv1.Exited, error) {
	pods := s.cfg.client.CoreV1().Pods(s.cfg.namespace)
	tick := time.NewTicker(s.pollEvery)
	defer tick.Stop()
	cancelled := ctx.Done()
	var giveUp <-chan time.Time
	var failing failures
	for {
		gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
		p, err := pods.Get(gctx, pod, metav1.GetOptions{})
		cancel()
		switch {
		case apierrors.IsNotFound(err) && s.stopped != "":
			return &runnerv1.Exited{Code: -1, Signal: s.stopped}, nil
		case apierrors.IsNotFound(err):
			return nil, status.Errorf(codes.Unavailable, "kuberunner: job %s's pod is gone; its step may have run to its end", s.job)
		case err != nil:
			// One failed answer, as while the control plane restarts, does
			// not end a step that may run for hours.
			logf(err, "read pod %s", pod)
			if failing.over() {
				return nil, status.Errorf(codes.Unavailable, "kuberunner: the cluster did not answer for job %s; its step may still run", s.job)
			}
		default:
			failing = failures{}
		}
		if p != nil {
			if e := s.exited(p); e != nil {
				return e, nil
			}
			if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
				// Ended with no word from the step, as when the kubelet
				// evicts the pod.
				logf(fmt.Errorf("%s", p.Status.Message), "pod %s ended without its step", pod)
				return nil, status.Errorf(codes.Unavailable, "kuberunner: job %s's pod ended without its step: %s",
					s.job, p.Status.Reason)
			}
		}
		if p != nil && giveUp == nil && p.DeletionTimestamp != nil {
			// Deleted by someone else, or by the cluster because its node
			// is out of reach: give it a while to say how the step ended.
			giveUp = time.After(2 * apiTimeout)
			if s.queued {
				s.once(ctx)
			}
		}
		select {
		case grace := <-stop:
			// A second stop changes nothing: the first one's grace holds.
			if giveUp == nil {
				giveUp = s.stop(ctx, pod, grace)
			}
		case <-cancelled:
			cancelled = nil
			if giveUp == nil {
				giveUp = s.stop(ctx, pod, runner.DefaultGrace)
			}
		case <-giveUp:
			return nil, status.Errorf(codes.Unavailable, "kuberunner: job %s's pod did not end; its step may still run", s.job)
		case <-tick.C:
		}
	}
}

// exited is how p's step ended, or nil while it runs.
func (s *step) exited(p *corev1.Pod) *runnerv1.Exited {
	for _, c := range p.Status.ContainerStatuses {
		t := c.State.Terminated
		if c.Name != container || t == nil {
			continue
		}
		switch {
		case t.Reason == "OOMKilled":
			return &runnerv1.Exited{Code: -1, Signal: "KILL"}
		case s.stopped != "" && t.ExitCode > 128:
			return &runnerv1.Exited{Code: -1, Signal: signalName(t.ExitCode - 128)}
		}
		return &runnerv1.Exited{Code: t.ExitCode}
	}
	return nil
}

// stop keeps the job from making another pod and deletes pod with grace,
// and returns when to give up waiting for it.
func (s *step) stop(ctx context.Context, pod string, grace time.Duration) <-chan time.Time {
	s.stopped = "TERM"
	s.once(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
	defer cancel()
	// Whole seconds, at least one: zero would remove the pod while its
	// step may still run.
	grace = min(grace, maxGrace)
	secs := max(1, int64((grace+time.Second-1)/time.Second))
	err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).Delete(ctx, pod, metav1.DeleteOptions{GracePeriodSeconds: &secs})
	logf(err, "delete pod %s", pod)
	return time.After(time.Duration(secs)*time.Second + apiTimeout)
}

// once keeps the step's job from making another pod: it deletes the job, and
// leaves the pod there is.
func (s *step) once(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
	defer cancel()
	orphan := metav1.DeletePropagationOrphan
	err := s.cfg.client.BatchV1().Jobs(s.cfg.namespace).Delete(ctx, s.job, metav1.DeleteOptions{PropagationPolicy: &orphan})
	logf(err, "keep job %s from making another pod", s.job)
}

// remove deletes this run's job and its pod, once the step has ended, and
// returns nil when nothing of it is left to delete.
func (s *step) remove(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	background := metav1.DeletePropagationBackground
	opts := metav1.DeleteOptions{PropagationPolicy: &background}
	if s.jobUID != "" {
		uid := types.UID(s.jobUID) // never a later run's job of the same name
		opts.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	var errs []error
	failed := func(err error, what, name string) {
		if err != nil && !apierrors.IsNotFound(err) {
			logf(err, what, name)
			errs = append(errs, err)
		}
	}
	if err := s.cfg.client.BatchV1().Jobs(s.cfg.namespace).Delete(ctx, s.job, opts); !apierrors.IsConflict(err) {
		failed(err, "delete job %s", s.job)
	}
	// The job's pods go with it; any the job no longer owns, after a stop,
	// go by name.
	list, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).List(ctx, metav1.ListOptions{LabelSelector: s.selector()})
	failed(err, "list job %s's pods", s.job)
	if err == nil {
		for _, p := range list.Items {
			failed(s.cfg.client.CoreV1().Pods(s.cfg.namespace).Delete(ctx, p.Name, metav1.DeleteOptions{}), "delete pod %s", p.Name)
		}
	}
	return errors.Join(errs...)
}

// logf writes what a cleanup could not do to standard error, which the
// host logs; a step's job or pod left behind is the cluster's to find.
func logf(err error, what string, args ...any) {
	if err != nil && !apierrors.IsNotFound(err) {
		fmt.Fprintf(os.Stderr, "kuberunner: %s: %v\n", fmt.Sprintf(what, args...), err)
	}
}

// copyLog streams the step's log, which holds both its streams, until it
// ends or ctx does.
func (s *step) copyLog(ctx context.Context, pod string) {
	rc, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).GetLogs(pod,
		&corev1.PodLogOptions{Container: container, Follow: true}).Stream(ctx)
	if err != nil {
		logf(err, "read pod %s's log", pod)
		return
	}
	defer func() { _ = rc.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := rc.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			_ = s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{
				Stream: runnerv1.Stream_STREAM_STDOUT, Data: data}}})
		}
		if err != nil {
			// io.EOF once the step ends; anything else ends the log early,
			// and the step's end is still read from its pod.
			return
		}
	}
}

func (s *step) send(e *runnerv1.RunEvent) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.stream.Send(e)
}

func exitedEvent(e *runnerv1.Exited) *runnerv1.RunEvent {
	return &runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: e}}
}

// signalName names the signals a stopped step ends by; others by number.
func signalName(n int32) string {
	switch n {
	case 9:
		return "KILL"
	case 15:
		return "TERM"
	case 2:
		return "INT"
	case 1:
		return "HUP"
	}
	return strconv.Itoa(int(n))
}
