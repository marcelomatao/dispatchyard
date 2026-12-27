package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// podsEvery is how often a node agent on Kubernetes reads its node's
// leases' pods from the brokers, and holds new ones at their memory.
const podsEvery = 2 * time.Second

// podUID is the form of a pod's uid, as the brokers give it.
var podUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// podHolder holds the pods of its node's running leases at their memory,
// in the cgroups the kubelet made for them under root, and keeps the
// most memory each used until the brokers take it. It makes, moves and
// stops nothing: it writes memory.high on a pod's own cgroup, which
// slows a pod above it, and never ends it.
type podHolder struct {
	root    string
	agent   *Agent
	pending *pending
	log     *slog.Logger
	// held are the pods held now, by lease: their cgroup and the most
	// memory they were seen to use.
	held map[string]*stepPeak
	// listed is whether the brokers' list was read before: a pod new in a
	// later one just started, unless it is in missed, the leases whose pods
	// were there in an earlier one and not held then.
	listed bool
	missed map[string]bool
	// refused are the listed leases whose pods run no step, each logged once.
	refused map[string]bool
	// dirs are the held pods' cgroups, by lease, as of the last pass, for
	// the agent's report, which runs beside it.
	dirs atomic.Pointer[map[string]string]
}

// heldDirs are the held pods' cgroups, by lease.
func (p *podHolder) heldDirs() map[string]string {
	if d := p.dirs.Load(); d != nil {
		return *d
	}
	return nil
}

// podsRootOK checks root is a cgroup v2 folder with the memory
// controller, which its pods' cgroups then have.
func podsRootOK(root string) error {
	b, err := os.ReadFile(filepath.Join(root, "cgroup.controllers")) //nolint:gosec // the operator's cgroup folder
	if err != nil || !slices.Contains(strings.Fields(string(b)), "memory") {
		return fmt.Errorf("%w: %s", ErrNoCgroups, root)
	}
	return nil
}

// podDir finds the cgroup of pod uid under root, as the kubelet names it
// with either cgroup driver: pod<uid> with cgroupfs, and
// kubepods-<class>-pod<uid with underscores>.slice with systemd. A pod is
// right under root (a Guaranteed pod) or under the folder of its class,
// besteffort or burstable, and nowhere else: a folder of that name inside
// a pod's own cgroup is not it.
func podDir(root, uid string) (string, error) {
	if !podUID.MatchString(uid) {
		return "", fmt.Errorf("node: %q is not a pod's uid", uid)
	}
	names := []string{"pod" + uid, "pod" + strings.ReplaceAll(uid, "-", "_") + ".slice"}
	var found string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error { //nolint:gosec // root is the operator's --kubernetes-pods folder
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // a folder that went away, or a file: look on
		}
		rel, _ := filepath.Rel(root, path)
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, string(filepath.Separator)) + 1
		}
		switch {
		case depth >= 2 && !qosClass(filepath.Base(filepath.Dir(path))):
			return filepath.SkipDir
		case depth > 2:
			return filepath.SkipDir
		}
		for _, n := range names {
			if d.Name() == n || strings.HasSuffix(d.Name(), "-"+n) {
				found = path
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", fmt.Errorf("node: no cgroup of pod %s under %s", uid, root)
	}
	return found, nil
}

// qosClass reports whether name is the folder the kubelet puts a class
// of pods in: besteffort or burstable, with either cgroup driver.
func qosClass(name string) bool {
	return name == "besteffort" || name == "burstable" ||
		strings.HasSuffix(name, "-besteffort.slice") || strings.HasSuffix(name, "-burstable.slice")
}

// hold reads the brokers' list of its node's leases' pods, holds each one
// not yet held at its memory, if StepPods says it runs a step, notes each held one's peak so far, and, for
// a pod gone from the list or from the node, keeps the peak it saw.
func (p *podHolder) hold(ctx context.Context) {
	// The held pods are measured first, also while the brokers are out of
	// reach. One whose cgroup is gone has ended.
	ended := map[string]bool{}
	for id, h := range p.held {
		if err := h.look(); errors.Is(err, os.ErrNotExist) {
			ended[id] = true
		}
	}
	var pods Pods
	if err := p.agent.get(ctx, PodsPath, &pods); err != nil {
		if ctx.Err() == nil {
			p.log.WarnContext(ctx, "read the node's leases' pods", "err", err)
		}
		return
	}
	listed := map[string]bool{}
	var steps map[string]bool // the steps' pods, read once a pass, when one is new
	for _, l := range pods.Pods {
		if _, err := leaseName(l.LeaseID); err != nil {
			continue
		}
		if ended[l.LeaseID] {
			continue
		}
		listed[l.LeaseID] = true
		h := p.held[l.LeaseID]
		if h == nil {
			dir, err := podDir(p.root, l.PodUID)
			if err != nil {
				// Not on this node yet, or the kubelet has not made it.
				continue
			}
			if steps == nil {
				if steps, err = p.agent.StepPods.UIDs(ctx); err != nil {
					p.log.WarnContext(ctx, "read which pods run steps; none more is held for now", "err", err)
					steps = map[string]bool{}
				}
			}
			if !steps[l.PodUID] {
				p.missed[l.LeaseID] = true
				if len(steps) > 0 && !p.refused[l.LeaseID] {
					p.log.WarnContext(ctx, "the brokers name a pod that runs no step; it is not held", "lease", l.LeaseID, "pod", l.PodUID)
					p.refused[l.LeaseID] = true
				}
				continue
			}
			h = &stepPeak{dir: dir, whole: p.listed && !p.missed[l.LeaseID]}
			_ = h.look()
			p.held[l.LeaseID] = h
		}
		// A lease granted no memory holds none: the pod is only measured.
		// Held, it is held again each time, whatever rewrote its limit, and
		// never below the agent's own floor.
		if want := strconv.FormatUint(p.agent.atLeast(l.MemoryBytes), 10); l.MemoryBytes > 0 && readTrim(filepath.Join(h.dir, "memory.high")) != want {
			if err := write(filepath.Join(h.dir, "memory.high"), want); err != nil && !errors.Is(err, os.ErrNotExist) {
				p.log.ErrorContext(ctx, "hold a pod at its lease's memory", "lease", l.LeaseID, "err", err)
			}
		}
	}
	for id := range p.refused {
		if !listed[id] {
			delete(p.refused, id)
		}
	}
	for id := range p.missed {
		if !listed[id] {
			delete(p.missed, id)
		}
	}
	for id, h := range p.held {
		if listed[id] {
			continue
		}
		if most := h.most(); most.MemoryBytes > 0 {
			if err := p.pending.keep(id, most); err != nil {
				p.log.ErrorContext(ctx, "keep a pod's peak", "lease", id, "err", err)
				continue
			}
		}
		delete(p.held, id)
	}
	p.listed = true
	dirs := make(map[string]string, len(p.held))
	for id, h := range p.held {
		dirs[id] = h.dir
	}
	p.dirs.Store(&dirs)
	p.pending.flush(ctx, p.agent.sendPeak)
}

// readTrim is the file at path, trimmed, or "" if it cannot be read.
func readTrim(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // a pod's cgroup file
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// run holds pods every podsEvery until ctx is done.
func (p *podHolder) run(ctx context.Context) {
	t := time.NewTicker(podsEvery)
	defer t.Stop()
	for {
		p.hold(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
