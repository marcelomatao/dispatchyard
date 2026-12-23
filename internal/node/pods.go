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
	held map[string]*heldPod
}

type heldPod struct {
	dir  string
	peak uint64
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
// kubepods-<class>-pod<uid with underscores>.slice with systemd. It
// looks two levels down, where the kubelet puts pods by their class.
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
		if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 2 {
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

// hold reads the brokers' list of its node's leases' pods, holds each one
// not yet held at its memory, notes each held one's peak so far, and, for
// a pod gone from the list or from the node, keeps the peak it saw.
func (p *podHolder) hold(ctx context.Context) {
	var pods Pods
	if err := p.agent.get(ctx, PodsPath, &pods); err != nil {
		if ctx.Err() == nil {
			p.log.WarnContext(ctx, "read the node's leases' pods", "err", err)
		}
		return
	}
	listed := map[string]bool{}
	for _, l := range pods.Pods {
		if _, err := leaseName(l.LeaseID); err != nil {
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
			if err := write(filepath.Join(dir, "memory.high"), strconv.FormatUint(l.MemoryBytes, 10)); err != nil {
				p.log.ErrorContext(ctx, "hold a pod at its lease's memory", "lease", l.LeaseID, "err", err)
				continue
			}
			h = &heldPod{dir: dir}
			p.held[l.LeaseID] = h
		}
		if m, err := peak(h.dir); err == nil && m > h.peak {
			h.peak = m
		} else if errors.Is(err, os.ErrNotExist) {
			// The pod is gone: its step ended.
			delete(listed, l.LeaseID)
		}
	}
	for id, h := range p.held {
		if listed[id] {
			continue
		}
		if h.peak > 0 {
			if err := p.pending.keep(id, h.peak); err != nil {
				p.log.ErrorContext(ctx, "keep a pod's peak", "lease", id, "err", err)
				continue
			}
		}
		delete(p.held, id)
	}
	p.pending.flush(ctx, p.agent.sendPeak)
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
