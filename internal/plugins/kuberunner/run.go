package kuberunner

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

// Defaults of Runner.
const (
	defaultPollEvery    = time.Second
	defaultStartTimeout = 5 * time.Minute
	defaultQueueTimeout = 24 * time.Hour
	// apiTimeout bounds each call that cleans up after a step.
	apiTimeout = 30 * time.Second
	// maxRemoveWait is the longest wait between two tries to delete a job.
	maxRemoveWait = 5 * time.Minute
)

// Runner serves the Plugin and Runner services for one namespace of a
// cluster.
type Runner struct {
	pluginv1.UnimplementedPluginServer
	runnerv1.UnimplementedRunnerServer

	serviceAccount string
	// pollEvery is how often a step's pod is looked at; startTimeout is
	// how long its pod may take to start.
	pollEvery, startTimeout time.Duration
	// queueTimeout is how long a step may wait in a queue before its pod is made.
	queueTimeout time.Duration
	steps        runner.Steps

	// closed ends, and removing waits for, the deleting of jobs whose runs
	// have ended.
	closed   chan struct{}
	removing sync.WaitGroup

	mu  sync.Mutex
	cfg *config
}

// New returns a runner that runs steps once it is configured, with the
// service account in ServiceAccount. Close it once it serves no more.
func New() *Runner {
	return &Runner{serviceAccount: ServiceAccount, pollEvery: defaultPollEvery, startTimeout: defaultStartTimeout, queueTimeout: defaultQueueTimeout,
		closed: make(chan struct{})}
}

// Close gives up on the jobs that could not be deleted yet.
func (r *Runner) Close() {
	close(r.closed)
	r.removing.Wait()
}

// keepRemoving goes on deleting s's job until nothing of it is left or r is
// closed, waiting longer after each try.
func (r *Runner) keepRemoving(ctx context.Context, s *step) {
	ctx, cancel := context.WithCancel(ctx)
	r.removing.Go(func() {
		defer cancel()
		for wait := r.pollEvery; ; wait = min(2*wait, maxRemoveWait) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if s.remove(ctx) == nil {
				return
			}
		}
	})
	r.removing.Go(func() {
		select {
		case <-r.closed:
			cancel()
		case <-ctx.Done():
		}
	})
}

// Describe says which plugin this is.
func (*Runner) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: Name, Kind: Kind, Version: Version}, nil
}

// Configure takes the grants: api, namespace and image.
func (r *Runner) Configure(ctx context.Context, req *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := map[string]string{}
	for _, gr := range req.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	cfg, err := configure(g, r.serviceAccount)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := cfg.checkPodSecurity(ctx); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
	return &pluginv1.ConfigureResponse{}, nil
}

// Stop asks a lease's step to end, and kills it after the grace.
func (r *Runner) Stop(_ context.Context, req *runnerv1.StopRequest) (*runnerv1.StopResponse, error) {
	if err := r.steps.Stop(req.GetLeaseId(), runner.Grace(req)); err != nil {
		return nil, err
	}
	return &runnerv1.StopResponse{}, nil
}

// Run runs the step as a job on its lease's node, or through its lease's queue, and removes the job
// once the step has ended. A job that cannot be deleted then it goes on
// deleting after it returns; until that is done, another run of the lease is
// AlreadyExists.
func (r *Runner) Run(req *runnerv1.RunRequest, stream grpc.ServerStreamingServer[runnerv1.RunEvent]) error {
	if err := runner.Check(req); err != nil {
		return err
	}
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()
	if cfg == nil {
		return status.Error(codes.FailedPrecondition, "kuberunner: not configured")
	}
	queue, queued := plugins.GrantFor(cfg.queues, req.GetCustomer(), req.GetMachine())
	if _, ok := plugins.GrantFor(cfg.nodes, req.GetCustomer(), req.GetMachine()); !ok && !queued {
		return status.Errorf(codes.NotFound, "kuberunner: no node or queue %q is granted for customer %q", req.GetMachine(), req.GetCustomer())
	}
	mark, err := runner.Signed(cfg.steps, req)
	if err != nil {
		return err
	}
	req = cfg.floor.Raise(req)
	stop := make(chan time.Duration, 1)
	done, err := r.steps.Begin(req.GetLeaseId(), func(grace time.Duration) {
		select {
		case stop <- grace:
		default:
		}
	})
	if err != nil {
		return err
	}
	defer done()
	ctx := stream.Context()
	if mark != "" {
		if err := cfg.keepMark(ctx, mark); err != nil {
			return err
		}
	}
	job := jobFor(cfg, req, queue)
	s := &step{cfg: cfg, job: job.Name, stream: stream, pollEvery: r.pollEvery, startTimeout: r.startTimeout, queued: queued, queueTimeout: r.queueTimeout, mayRun: !queued}
	whatever := context.WithoutCancel(ctx) // deleted however the call ends
	cctx, cancel := context.WithTimeout(ctx, apiTimeout)
	made, err := cfg.client.BatchV1().Jobs(cfg.namespace).Create(cctx, job, metav1.CreateOptions{})
	cancel()
	if err == nil {
		s.jobUID = string(made.UID)
	}
	switch {
	case apierrors.IsAlreadyExists(err):
		// Not this run's: left by one that ended without its cleanup.
		return status.Errorf(codes.AlreadyExists, "kuberunner: job %s is there already", job.Name)
	case err != nil:
		// The server may have made it all the same. One for a queue never
		// begins its step then, and ends by itself.
		_ = s.remove(whatever)
		return status.Errorf(codes.Unavailable, "kuberunner: make job %s: %v", job.Name, err)
	}
	defer func() {
		if s.remove(whatever) != nil {
			r.keepRemoving(whatever, s)
		}
	}()
	return s.run(ctx, stop)
}
