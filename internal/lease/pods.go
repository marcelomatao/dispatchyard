package lease

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// podUID is the form of a Kubernetes pod's uid, which names its cgroup.
var podUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// dnsName is the form of a Kubernetes node's or queue's name.
var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// Pod is the Kubernetes pod a step runs in: its uid, the node it is on, empty
// when that is the machine its lease holds, and whether the pod itself is
// limited to the lease's memory.
type Pod struct {
	UID, Node string
	Limited   bool
}

// Placed records that customer c's running lease id, on machine, runs its
// step in pod, as runner says, which made
// it. A lease on another machine, or of none, is ErrNoLease; one that is
// not running, or placed already, ErrMove; a pod uid or a node's name that is
// not one, ErrInvalid. So is a pod with no limit on a node that no agent has
// reported to this customer's log: nothing would hold its step.
func (s *Service) Placed(ctx context.Context, c eventlog.CustomerID, runner, machine, id string, pod Pod) error {
	if !podUID.MatchString(pod.UID) {
		return fmt.Errorf("%w: %q is not a pod's uid", ErrInvalid, pod.UID)
	}
	if pod.Node != "" && !dnsName.MatchString(pod.Node) {
		return fmt.Errorf("%w: %q is not a node's name", ErrInvalid, pod.Node)
	}
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		switch {
		case !ok || machine == "" || l.Machine != machine:
			return nil, ErrNoLease
		case l.State != Running:
			return nil, fmt.Errorf("%w: lease %s is %s, not running", ErrMove, id, l.State)
		case l.Pod != "":
			return nil, fmt.Errorf("%w: lease %s is placed already", ErrMove, id)
		}
		elsewhere := l.Queue || pod.Node != "" && pod.Node != machine
		if _, reported := v.resources.Machine(pod.Node); elsewhere && !pod.Limited && !reported {
			return nil, fmt.Errorf("%w: node %q has no agent of customer %s to hold the step, and its pod has no memory limit",
				ErrInvalid, pod.Node, c)
		}
		return []eventlog.Event{placed(c, runner, machine, id, pod, s.clock())}, nil
	}, func(*View) {})
	if err != nil {
		return fmt.Errorf("lease: placed: %w", err)
	}
	return nil
}

// PodHeld is a running lease's pod on a machine, and the memory its node
// agent holds the pod at.
type PodHeld struct {
	LeaseID     string `json:"lease_id"`
	PodUID      string `json:"pod_uid"`
	MemoryBytes uint64 `json:"memory_bytes"`
}

// on reports whether l's step runs on machine: the machine it holds, or the
// node its pod is on.
func (l Lease) on(machine string) bool {
	return machine != "" && (l.Machine == machine || l.Node == machine)
}

// PodsOn returns, in lease order, the pods of customer c's running leases
// whose steps run on machine, with the memory each is held at: the room admission held
// for its step.
func (s *Service) PodsOn(ctx context.Context, c eventlog.CustomerID, machine string) ([]PodHeld, error) {
	var out []PodHeld
	err := s.Read(ctx, c, func(v *View) {
		for _, l := range v.Open() {
			if l.State == Running && l.on(machine) && l.Pod != "" {
				out = append(out, PodHeld{LeaseID: l.ID, PodUID: l.Pod, MemoryBytes: l.Room.MemoryBytes})
			}
		}
	})
	slices.SortFunc(out, func(a, b PodHeld) int { return strings.Compare(a.LeaseID, b.LeaseID) })
	return out, err
}
