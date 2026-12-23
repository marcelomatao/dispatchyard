package sshrunner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

// scopeTimeout bounds each call to the user's manager.
const scopeTimeout = 30 * time.Second

// Defaults of Runner: how long a machine has from login to the gate
// opening, and a killed step's session to end before the runner drops
// the connection.
const (
	defaultSetupTimeout = time.Minute
	defaultGiveUpAfter  = 30 * time.Second
)

// scopes are the systemd scopes a step is held in: on a machine, those of
// the login user's own manager.
type scopes interface {
	// start puts process pid in a new scope named unit, held at caps.
	start(ctx context.Context, unit string, pid uint32, caps *runnerv1.Caps) error
	// memory is the most memory unit held, as its manager tells it, or
	// zero when it cannot tell.
	memory(ctx context.Context, unit string) uint64
	// kill sends sig to every process in unit.
	kill(ctx context.Context, unit string, sig syscall.Signal) error
	close()
}

// errGaveUp is the end of a step whose session did not end once it was
// killed.
var errGaveUp = errors.New("sshrunner: the step's session did not end after it was killed")

// step is one step running on a machine.
type step struct {
	scopes scopes
	unit   string
	stream grpc.ServerStreamingServer[runnerv1.RunEvent]
	// conn is the step's connection: closing it ends every read on it.
	conn io.Closer
	// setupDone is called once the gate opens, or the step ends before.
	setupDone func()
	// giveUpAfter is how long a killed step's session has to end.
	giveUpAfter time.Duration
	sendMu      sync.Mutex
	peak        atomic.Uint64
}

// run starts the step's session, puts its process in its scope before
// opening the gate, streams what it writes and then how it ended.
func (s *step) run(ctx context.Context, c *ssh.Client, req *runnerv1.RunRequest, stop <-chan time.Duration) error {
	sess, err := c.NewSession()
	if err != nil {
		return status.Errorf(codes.Unavailable, "sshrunner: %v", err)
	}
	defer func() { _ = sess.Close() }()
	stdin, err1 := sess.StdinPipe()
	stdout, err2 := sess.StdoutPipe()
	stderr, err3 := sess.StderrPipe()
	if err := errors.Join(err1, err2, err3, sess.Start(remoteCommand(req.GetArgv()))); err != nil {
		return status.Errorf(codes.Unavailable, "sshrunner: %v", err)
	}
	out := bufio.NewReader(stdout)
	pid, err := pidOf(out)
	if err == nil {
		err = s.scopes.start(ctx, s.unit, pid, req.GetCaps())
	}
	if err != nil {
		// The gate stays shut, so the step never runs uncapped.
		_ = stdin.Close()
		return status.Errorf(codes.FailedPrecondition, "%v", err)
	}
	select {
	case <-stop:
		// Stopped while it was made ready: the gate stays shut, and the
		// step never runs, nor says it started.
		_ = stdin.Close()
		s.setupDone()
		return s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: -1, Signal: "TERM"}}})
	default:
	}
	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		return status.Errorf(codes.Unavailable, "sshrunner: open the gate: %v", err)
	}
	_ = stdin.Close()
	s.setupDone()
	if err := s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: s.unit}}}); err != nil {
		s.signal(ctx, syscall.SIGKILL)
		return err
	}
	var copies sync.WaitGroup
	copies.Go(func() { s.copy(out, runnerv1.Stream_STREAM_STDOUT) })
	copies.Go(func() { s.copy(stderr, runnerv1.Stream_STREAM_STDERR) })
	sampling, stopSampling := context.WithCancel(ctx)
	var sampled sync.WaitGroup
	sampled.Go(func() { s.sample(sampling) })
	waited := make(chan error, 1)
	go func() { waited <- sess.Wait() }()
	err = s.wait(ctx, waited, stop)
	if errors.Is(err, errGaveUp) {
		// Its output would never end: drop the connection, which ends it.
		_ = s.conn.Close()
	}
	stopSampling()
	sampled.Wait()
	copies.Wait()
	// What the step left behind in its scope goes with it.
	s.signal(ctx, syscall.SIGKILL)
	e, err := exited(err, s.peak.Load())
	if err != nil {
		return err
	}
	return s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: e}})
}

// wait waits for the step's session to end. Asked to stop, or when the
// call is cancelled, it asks the step to end and kills it after the grace.
func (s *step) wait(ctx context.Context, waited <-chan error, stop <-chan time.Duration) error {
	cancelled := ctx.Done()
	var kill, giveUp <-chan time.Time
	// A second stop changes nothing: the first one's grace holds.
	stopping := false
	for {
		select {
		case err := <-waited:
			return err
		case grace := <-stop:
			if !stopping {
				stopping = true
				s.signal(ctx, syscall.SIGTERM)
				kill = time.After(grace)
			}
		case <-cancelled:
			cancelled = nil
			if !stopping {
				stopping = true
				s.signal(ctx, syscall.SIGTERM)
				kill = time.After(runner.DefaultGrace)
			}
		case <-kill:
			kill = nil
			s.signal(ctx, syscall.SIGKILL)
			giveUp = time.After(s.giveUpAfter)
		case <-giveUp:
			return errGaveUp
		}
	}
}

func (s *step) signal(ctx context.Context, sig syscall.Signal) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scopeTimeout)
	defer cancel()
	_ = s.scopes.kill(ctx, s.unit, sig)
}

// sample keeps the most memory the step's scope held, until ctx ends.
func (s *step) sample(ctx context.Context) {
	t := time.NewTicker(sampleEvery)
	defer t.Stop()
	for {
		if m := s.scopes.memory(ctx, s.unit); m > s.peak.Load() {
			s.peak.Store(m)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// copy streams what the step writes on one stream, until it ends. Once
// the caller is gone it still reads, so the step is never held up.
func (s *step) copy(r io.Reader, stream runnerv1.Stream) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			_ = s.send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Stream: stream, Data: data}}})
		}
		if err != nil {
			return
		}
	}
}

func (s *step) send(e *runnerv1.RunEvent) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.stream.Send(e)
}
