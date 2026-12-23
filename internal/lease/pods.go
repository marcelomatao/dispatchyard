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

// Placed records that customer c's running lease id, on machine, runs its
// step in the Kubernetes pod whose uid is pod, as runner says, which made
// it. A lease on another machine, or of none, is ErrNoLease; one that is
// not running, or placed already, ErrMove; a pod uid that is not one,
// ErrInvalid.
func (s *Service) Placed(ctx context.Context, c eventlog.CustomerID, runner, machine, id, pod string) error {
	if !podUID.MatchString(pod) {
		return fmt.Errorf("%w: %q is not a pod's uid", ErrInvalid, pod)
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

// PodsOn returns, in lease order, the pods of customer c's running leases
// on machine, with the memory each is held at: the room admission held
// for its step.
func (s *Service) PodsOn(ctx context.Context, c eventlog.CustomerID, machine string) ([]PodHeld, error) {
	var out []PodHeld
	err := s.Read(ctx, c, func(v *View) {
		for _, l := range v.Leases() {
			if l.State == Running && l.Machine == machine && machine != "" && l.Pod != "" {
				out = append(out, PodHeld{LeaseID: l.ID, PodUID: l.Pod, MemoryBytes: v.policy.size(l.Step.Kind, l.Estimate).MemoryBytes})
			}
		}
	})
	slices.SortFunc(out, func(a, b PodHeld) int { return strings.Compare(a.LeaseID, b.LeaseID) })
	return out, err
}
