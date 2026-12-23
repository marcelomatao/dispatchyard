package kuberunner

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

// logsGrace is how long the step's log may run on once its pod ended.
const logsGrace = 5 * time.Second

// cannotStart are the reasons a container waits that no wait mends.
var cannotStart = map[string]bool{
	"ImagePullBackOff": true, "InvalidImageName": true, "ErrImageNeverPull": true,
	"CreateContainerConfigError": true, "CreateContainerError": true,
}

// step is one step running as a job.
type step struct {
	cfg                     *config
	job                     string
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
	pod, err := s.started(ctx, stop)
	if err != nil || pod == "" {
		if err == nil {
			err = s.send(exitedEvent(&runnerv1.Exited{Code: -1, Signal: s.stopped}))
		}
		return err
	}
	if err := s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: "job/" + s.job}}}); err != nil {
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

// started returns the name of the step's pod once it runs or ended, or
// "" when the step was stopped before.
func (s *step) started(ctx context.Context, stop <-chan time.Duration) (string, error) {
	tick := time.NewTicker(s.pollEvery)
	defer tick.Stop()
	deadline := time.After(s.startTimeout)
	for {
		p, err := s.pod(ctx)
		if err != nil && !apierrors.IsNotFound(err) {
			return "", status.Errorf(codes.Unavailable, "kuberunner: job %s: %v", s.job, err)
		}
		if p != nil {
			switch p.Status.Phase {
			case corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed:
				return p.Name, nil
			}
			for _, c := range p.Status.ContainerStatuses {
				if w := c.State.Waiting; w != nil && cannotStart[w.Reason] {
					return "", status.Errorf(codes.FailedPrecondition, "kuberunner: job %s cannot start: %s: %s", s.job, w.Reason, w.Message)
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-stop:
			s.stopped = "TERM"
			return "", nil
		case <-deadline:
			return "", status.Errorf(codes.DeadlineExceeded, "kuberunner: job %s did not start within %v", s.job, s.startTimeout)
		case <-tick.C:
		}
	}
}

// pod is the step's pod, or a NotFound error while there is none.
func (s *step) pod(ctx context.Context) (*corev1.Pod, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	list, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).List(ctx, metav1.ListOptions{LabelSelector: labelJob + "=" + s.job})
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
	for {
		gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
		p, err := pods.Get(gctx, pod, metav1.GetOptions{})
		cancel()
		switch {
		case apierrors.IsNotFound(err) && s.stopped != "":
			return &runnerv1.Exited{Code: -1, Signal: s.stopped}, nil
		case err != nil:
			return nil, status.Errorf(codes.Unavailable, "kuberunner: pod %s: %v", pod, err)
		}
		if e := s.exited(p); e != nil {
			return e, nil
		}
		if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			// Ended with no word from the step, as when the kubelet
			// refuses or evicts the pod.
			return nil, status.Errorf(codes.Unavailable, "kuberunner: pod %s ended without its step: %s %s",
				pod, p.Status.Reason, p.Status.Message)
		}
		if giveUp == nil && (p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodUnknown) {
			// Deleted by someone else, or its node out of reach: give it
			// a while to say how the step ended.
			giveUp = time.After(2 * apiTimeout)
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
			return nil, status.Errorf(codes.Unavailable, "kuberunner: pod %s did not end", pod)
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
	defer cancel()
	orphan := metav1.DeletePropagationOrphan
	err := s.cfg.client.BatchV1().Jobs(s.cfg.namespace).Delete(ctx, s.job, metav1.DeleteOptions{PropagationPolicy: &orphan})
	logf(err, "keep job %s from making another pod", s.job)
	secs := int64(grace / time.Second)
	err = s.cfg.client.CoreV1().Pods(s.cfg.namespace).Delete(ctx, pod, metav1.DeleteOptions{GracePeriodSeconds: &secs})
	logf(err, "delete pod %s", pod)
	return time.After(grace + apiTimeout)
}

// remove deletes the step's job and its pod, once the step has ended.
func (s *step) remove(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
	defer cancel()
	background := metav1.DeletePropagationBackground
	err := s.cfg.client.BatchV1().Jobs(s.cfg.namespace).Delete(ctx, s.job, metav1.DeleteOptions{PropagationPolicy: &background})
	logf(err, "delete job %s", s.job)
	// The job's pods go with it; any the job no longer owns, after a stop,
	// go by name.
	list, err := s.cfg.client.CoreV1().Pods(s.cfg.namespace).List(ctx, metav1.ListOptions{LabelSelector: labelJob + "=" + s.job})
	logf(err, "list job %s's pods", s.job)
	if err == nil {
		for _, p := range list.Items {
			logf(s.cfg.client.CoreV1().Pods(s.cfg.namespace).Delete(ctx, p.Name, metav1.DeleteOptions{}), "delete pod %s", p.Name)
		}
	}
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
