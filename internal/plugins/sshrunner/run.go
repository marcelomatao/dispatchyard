package sshrunner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

// dialTimeout bounds logging in to a machine.
const dialTimeout = 20 * time.Second

// sampleEvery is how often the runner reads a running step's memory.
const sampleEvery = 200 * time.Millisecond

// Runner serves the Plugin and Runner services for machines reached
// over ssh.
type Runner struct {
	pluginv1.UnimplementedPluginServer
	runnerv1.UnimplementedRunnerServer

	// knownHosts is the file the granted host keys are written to.
	knownHosts string
	// scopes reaches the login user's manager on a machine; tests put a
	// stand-in here.
	scopes func(context.Context, *ssh.Client) (scopes, error)
	// setupTimeout bounds the time from login to the gate opening;
	// giveUpAfter is how long a killed step's session has to end.
	setupTimeout, giveUpAfter time.Duration
	// marks is the folder on a machine, as its shell reads it, that holds the
	// marks of the signatures used there.
	marks string
	steps runner.Steps

	mu  sync.Mutex
	cfg *config
}

// Describe says which plugin this is.
func (*Runner) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: Name, Kind: Kind, Version: Version}, nil
}

// Configure takes the grants: machines, known_hosts and key.
func (r *Runner) Configure(_ context.Context, req *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := map[string]string{}
	for _, gr := range req.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	cfg, err := configure(g, r.knownHosts)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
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

// Run runs the step on its machine, in a scope held at its caps.
func (r *Runner) Run(req *runnerv1.RunRequest, stream grpc.ServerStreamingServer[runnerv1.RunEvent]) error {
	if err := runner.Check(req); err != nil {
		return err
	}
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()
	if cfg == nil {
		return status.Error(codes.FailedPrecondition, "sshrunner: not configured")
	}
	m, ok := plugins.GrantFor(cfg.machines, req.GetCustomer(), req.GetMachine())
	if !ok {
		return status.Errorf(codes.NotFound, "sshrunner: no machine %q is granted for customer %q", req.GetMachine(), req.GetCustomer())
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
	c, err := dial(ctx, m, cfg)
	if err != nil {
		return status.Errorf(codes.Unavailable, "sshrunner: machine %s: %v", req.GetMachine(), err)
	}
	defer func() { _ = c.Close() }()
	// Until the gate opens, a cancelled call or a machine that stops
	// answering ends the run by closing the connection, which ends every
	// read and call on it.
	timer := time.AfterFunc(r.setupTimeout, func() { _ = c.Close() })
	unwatch := context.AfterFunc(ctx, func() { _ = c.Close() })
	setupDone := func() { timer.Stop(); unwatch() }
	defer setupDone()
	if shell, err := output(c, `echo "$SHELL"`); err != nil || !posixShell(shell) {
		return status.Errorf(codes.FailedPrecondition,
			"sshrunner: machine %s: the login shell %q is not a POSIX shell, which the runner's quoting needs (%v)", req.GetMachine(), shell, err)
	}
	if mark != "" {
		if err := keepMark(c, r.marks, mark); err != nil {
			return err
		}
	}
	sc, err := r.scopes(ctx, c)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "sshrunner: machine %s: %v", req.GetMachine(), err)
	}
	defer sc.close()
	s := &step{scopes: sc, unit: "dy-" + req.GetLeaseId() + ".scope", stream: stream, conn: c,
		setupDone: setupDone, giveUpAfter: r.giveUpAfter}
	return s.run(ctx, c, req, stop)
}

// dial logs in to m as cfg says, within dialTimeout.
func dial(ctx context.Context, m machine, cfg *config) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = nc.SetDeadline(deadline)
	conn, chans, reqs, err := ssh.NewClientConn(nc, m.addr, &ssh.ClientConfig{
		User:              m.user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(cfg.signer)},
		HostKeyCallback:   cfg.hostKey,
		HostKeyAlgorithms: m.algos,
	})
	if err != nil {
		return nil, errors.Join(err, nc.Close())
	}
	_ = nc.SetDeadline(time.Time{})
	return ssh.NewClient(conn, chans, reqs), nil
}

// maxBeforeGate bounds what a login shell may print before the gate's
// line.
const maxBeforeGate = 64 << 10

// pidOf reads the step's process id from the gate's line, past what the
// login shell's start-up files printed, up to maxBeforeGate.
func pidOf(out *bufio.Reader) (uint32, error) {
	var line []byte
	for read := 0; read <= maxBeforeGate; {
		b, err := out.ReadByte()
		if err != nil {
			return 0, fmt.Errorf("sshrunner: the step's process id: %w", err)
		}
		read++
		if b != '\n' {
			if len(line) < 128 {
				line = append(line, b)
			}
			continue
		}
		if rest, ok := strings.CutPrefix(strings.TrimSpace(string(line)), pidMark); ok {
			pid, err := strconv.ParseUint(rest, 10, 32)
			if err != nil || pid == 0 {
				return 0, fmt.Errorf("sshrunner: the step's process id: %q", rest)
			}
			return uint32(pid), nil
		}
		line = line[:0]
	}
	return 0, errors.New("sshrunner: the login shell printed too much before the step's process id")
}

// exited is how a step's session ended. A session that ended without
// saying how, as when the connection drops, is no exit: the step may
// still run.
func exited(err error, peak uint64) (*runnerv1.Exited, error) {
	var exit *ssh.ExitError
	switch {
	case err == nil:
		return &runnerv1.Exited{PeakMemoryBytes: peak}, nil
	case errors.As(err, &exit) && exit.Signal() != "":
		return &runnerv1.Exited{Code: -1, Signal: exit.Signal(), PeakMemoryBytes: peak}, nil
	case errors.As(err, &exit):
		return &runnerv1.Exited{Code: int32(exit.ExitStatus()), PeakMemoryBytes: peak}, nil //nolint:gosec // an exit status fits
	case errors.Is(err, errGaveUp):
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return nil, status.Errorf(codes.Unavailable,
		"sshrunner: the connection to the machine ended before the step said how it ended, and it may still run: %v", err)
}
