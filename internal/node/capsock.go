package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/peercred"
)

// CapRequest is what dispatchyard exec asks the node agent on its socket:
// to cap the asking process, itself, under a lease granted on this
// machine. The agent caps the process that connected, which the kernel
// names, never one the request names, and runs nothing.
type CapRequest struct {
	Lease string `json:"lease"`
	// StartToken is the lease's start token, which request_lease gave its
	// agent; the broker checks it, so only a process that holds it starts
	// the lease.
	StartToken string `json:"start_token,omitempty"`
}

// CapAnswer is the agent's answer: the cap the process is now held at, or
// why it is not.
type CapAnswer struct {
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
	Error       string `json:"error,omitempty"`
}

// capTimeout bounds one request on the socket.
const capTimeout = 30 * time.Second

// capServer answers CapRequests on the agent's socket.
type capServer struct {
	agent   *Agent
	groups  *cgroups
	pending *pending
	log     *slog.Logger
	wg      sync.WaitGroup
}

// listenCaps opens the socket at path for the members of group gid, or,
// with no group, for every local user, since a process can only ask to
// cap itself.
func listenCaps(ctx context.Context, path string, gid *int) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("node: remove the old socket %s: %w", path, err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("node: open the socket %s: %w", path, err)
	}
	if gid != nil {
		if err := os.Chown(path, -1, *gid); err != nil {
			return nil, errors.Join(fmt.Errorf("node: give the socket %s to group %d: %w", path, *gid, err), ln.Close())
		}
		if err := os.Chmod(path, 0o660); err != nil { //nolint:gosec // the group's members may cap their own process
			return nil, errors.Join(fmt.Errorf("node: open the socket %s: %w", path, err), ln.Close())
		}
		return ln, nil
	}
	if err := os.Chmod(path, 0o666); err != nil { //nolint:gosec // every local user may cap their own process
		return nil, errors.Join(fmt.Errorf("node: open the socket %s: %w", path, err), ln.Close())
	}
	return ln, nil
}

// serve answers on ln until ctx is done, then waits for the steps it
// watches to stop being watched. It watches first the steps capped before
// it started, by an agent that stopped: their caps held all along.
func (s *capServer) serve(ctx context.Context, ln net.Listener) {
	for id, dir := range s.groups.capped() {
		s.wg.Go(func() { s.watch(ctx, id, &stepPeak{dir: dir}) })
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			break
		}
		s.wg.Go(func() { s.answer(ctx, conn) })
	}
	s.wg.Wait()
}

// answer caps the process that connected under the lease it asks for,
// then watches the step until it ends and records its peak.
func (s *capServer) answer(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(capTimeout))
	reply := func(a CapAnswer) { _ = json.NewEncoder(conn).Encode(a) }
	pid, err := peercred.PID(conn)
	if err != nil {
		reply(CapAnswer{Error: "the agent cannot tell which process is asking"})
		return
	}
	var req CapRequest
	if err := json.NewDecoder(io.LimitReader(conn, 4<<10)).Decode(&req); err != nil {
		reply(CapAnswer{Error: "the request is not a cap request"})
		return
	}
	if _, err := leaseName(req.Lease); err != nil {
		reply(CapAnswer{Error: err.Error()})
		return
	}
	var limit Cap
	if err := s.agent.post(ctx, leasePath(StartPath, req.Lease), Start{StartToken: req.StartToken}, &limit); err != nil {
		reply(CapAnswer{Error: err.Error()})
		return
	}
	memoryHigh := s.agent.atLeast(limit.MemoryBytes)
	if memoryHigh != limit.MemoryBytes {
		s.log.WarnContext(ctx, "a cap below the agent's floor was raised to it", "lease", req.Lease,
			"answered", limit.MemoryBytes, "held_at", memoryHigh)
	}
	dir, err := s.groups.capProcess(req.Lease, memoryHigh, pid)
	if err != nil {
		s.log.ErrorContext(ctx, "cap a step", "lease", req.Lease, "err", err)
		reply(CapAnswer{Error: "the agent could not cap the step: " + err.Error()})
		return
	}
	reply(CapAnswer{MemoryBytes: memoryHigh})
	_ = conn.Close()
	s.watch(ctx, req.Lease, &stepPeak{dir: dir, whole: true})
}

// watch follows step's memory until it ends, keeps its peak until the
// brokers take it, and removes its cgroup. Its cap holds whether or not
// the brokers can be reached: it is the kernel's to keep.
func (s *capServer) watch(ctx context.Context, id string, step *stepPeak) {
	if waitEmpty(ctx, step.dir, func() { _ = step.look() }) != nil {
		return
	}
	err := step.count()
	p := step.most()
	if p.MemoryBytes > 0 || err == nil {
		err = s.pending.keep(id, p)
	}
	if err != nil {
		// The cgroup stays, so the next start of the agent tries again.
		s.log.ErrorContext(ctx, "keep a step's peak", "lease", id, "err", err)
		return
	}
	if err := os.Remove(step.dir); err != nil {
		s.log.WarnContext(ctx, "remove a step's cgroup", "lease", id, "err", err)
	}
	s.pending.flush(ctx, s.agent.sendPeak)
}

// sendPeak sends lease id's peak to the brokers. Those older than this agent
// refuse one that says it is without caches: they get the number alone.
func (a *Agent) sendPeak(ctx context.Context, id string, p Peak) error {
	err := a.post(ctx, leasePath(PeakPath, id), p, nil)
	var refused *RefusedError
	if p.WithoutCaches && errors.As(err, &refused) && refused.Status == http.StatusBadRequest {
		p.WithoutCaches = false
		return a.post(ctx, leasePath(PeakPath, id), p, nil)
	}
	return err
}

// leasePath is route with the lease id in place of {id}.
func leasePath(route, id string) string {
	return route[:len("/machines/v1/leases/")] + id + route[len("/machines/v1/leases/{id}"):]
}
