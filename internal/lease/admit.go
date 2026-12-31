package lease

import (
	"fmt"
	"math"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// decision is admission's answer for a lease: the machine or model account
// to grant it on, or, when neither is set, why it waits.
type decision struct {
	machine, account, reason string
	// queue says that machine is a queue of another scheduler's.
	queue bool
	// room is what is held on the machine for the step.
	room Room
	// model is what the broker chose for a model call, if it chose, and
	// explored whether it is another than the best.
	model    string
	explored bool
}

// admit decides, in code alone, whether lease l can be granted now and
// where: within the policy's limits on leases per agent and per customer,
// a model call on an account with every quota left, any other step on a
// machine that is not tight and keeps its step's size free in memory and
// disk without reaching the tight line, whose last report is no older
// than the policy's StaleAfter at now (a zero now checks no age). A kind that
// the policy gives to a queue gets that queue, at once. It never
// calls a model.
func (v *View) admit(l Lease, now time.Time) decision {
	agent, customer := 0, 0
	for _, o := range v.open {
		if o.ID != l.ID && o.State.HoldsRoom() {
			customer++
			if o.Agent == l.Agent {
				agent++
			}
		}
	}
	most := v.policy.limits(v.customer)
	switch {
	case agent >= most.PerAgent:
		return decision{reason: fmt.Sprintf("%s holds %d leases, its most at once", l.Agent, agent)}
	case customer >= most.PerCustomer:
		return decision{reason: fmt.Sprintf("the customer holds %d leases, its most at once", customer)}
	}
	if l.Step.Kind == "model_call" {
		c, chosen := v.policy.Models[l.Step.TaskClass]
		var spare map[string]float64 // nil when the call goes by no forecast
		if v.waits(l, now) {
			if spare = v.toSpare(func(account string) bool { return !chosen || c.mayUse(account) }, now); spare != nil && len(spare) == 0 {
				return decision{reason: reasonWaits}
			}
		}
		switch {
		case chosen:
			return v.admitModel(l, c, spare, now)
		case spare != nil:
			return decision{account: mostSpare(spare)}
		}
		return v.admitCall(now)
	}
	if d, ok := v.admitQueue(l.Step.Kind, v.size(l)); ok {
		return d
	}
	return v.admitStep(l.Step.Kind, v.sizeFor(l, now), now)
}

// admitCall picks the model account whose scarcest quota has the most
// left, among those with every quota left. A quota that has reset by now,
// when now is given, is all there, and an account with no quotas has no
// limit, so more left than any other. One that only the broker's own calls
// may use is passed over.
func (v *View) admitCall(now time.Time) decision {
	best, bestLeft := "", -1.0
	for _, a := range v.resources.Accounts() {
		if a.BrokerOnly {
			continue
		}
		left := math.Inf(1)
		for _, q := range a.Quotas {
			if now.IsZero() || now.Before(q.ResetsAt) {
				left = min(left, float64(q.Room())/float64(q.Limit))
			} else {
				left = min(left, 1)
			}
		}
		if left > 0 && left > bestLeft {
			best, bestLeft = a.Name, left
		}
	}
	if best == "" {
		return decision{reason: "no model account has quota left"}
	}
	return decision{account: best}
}

// admitStep picks the machine with the most memory left after the step,
// among those not tight that have size free and stay below the tight line
// with it, and, where the policy goes by what was learned, among the ones of
// them that run steps of kind best. A machine whose last report is older than the policy's
// StaleAfter is passed over: its agent may have stopped.
func (v *View) admitStep(kind string, size Room, now time.Time) decision {
	machines := v.resources.Machines()
	if len(machines) == 0 {
		return decision{reason: "no machine has reported its room"}
	}
	type fit struct {
		name string
		left uint64
		cost float64
	}
	var fits []fit
	anyEased, anyFresh, least := false, false, math.Inf(1)
	for _, m := range machines {
		if v.policy.OnlyMachine != "" && m.Name != v.policy.OnlyMachine {
			continue
		}
		if v.stale(m, now) {
			continue
		}
		anyFresh = true
		if v.tight[m.Name] {
			continue
		}
		anyEased = true
		mem, disk := v.free(m)
		if mem < size.MemoryBytes || disk < size.DiskBytes {
			continue
		}
		mem, disk = mem-size.MemoryBytes, disk-size.DiskBytes
		if fraction(m.Memory.Total-mem, m.Memory.Total) >= v.policy.EnterTight ||
			fraction(m.Disk.Total-disk, m.Disk.Total) >= v.policy.EnterTight {
			continue
		}
		f := fit{name: m.Name, left: mem, cost: v.paceCost(m.Name, kind, now)}
		fits, least = append(fits, f), min(least, f.cost)
	}
	best, bestLeft := "", uint64(0)
	for _, f := range fits {
		if f.cost <= least*paceBand && (best == "" || f.left > bestLeft) {
			best, bestLeft = f.name, f.left
		}
	}
	switch {
	case best != "":
		return decision{machine: best, room: size}
	case !anyFresh:
		return decision{reason: fmt.Sprintf("no machine has reported its room in the last %s", v.policy.StaleAfter)}
	case !anyEased:
		return decision{reason: "every machine is tight"}
	}
	return decision{reason: fmt.Sprintf("no machine has %.1f GiB of memory and %.1f GiB of disk free",
		float64(size.MemoryBytes)/gib, float64(size.DiskBytes)/gib)}
}

// stale reports whether machine m's last report is too old at now to grant
// on it; a zero now checks no age.
func (v *View) stale(m resource.MachineRoom, now time.Time) bool {
	return !now.IsZero() && now.Sub(m.ReportedAt) > v.policy.StaleAfter
}

// free is the memory and disk machine m has free for a new step: what it
// last reported, less the room of each lease on it that its step does not
// use yet, until the lease is released. A step's memory use is the one in
// the report; a step the report does not measure keeps its whole size. No
// report measures a step's disk, so its whole size of disk is kept too.
func (v *View) free(m resource.MachineRoom) (mem, disk uint64) {
	mem, disk = m.Memory.Free, m.Disk.Free
	used := make(map[string]uint64, len(m.Steps))
	for _, s := range m.Steps {
		used[s.LeaseID] = s.MemoryBytes
	}
	for _, l := range v.open {
		if l.Machine != m.Name || !l.State.HoldsRoom() {
			continue
		}
		mem -= min(mem, l.Room.MemoryBytes-min(l.Room.MemoryBytes, used[l.ID]))
		disk -= min(disk, l.Room.DiskBytes)
	}
	return mem, disk
}
