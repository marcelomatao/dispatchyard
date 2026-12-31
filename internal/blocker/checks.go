package blocker

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Defaults for Checks.
const (
	// DefaultMaxEvidenceAge is how long before a blocker is raised its
	// evidence may have been seen. Older evidence may no longer hold, so the
	// agent is asked to look again before anyone is asked to decide on it.
	DefaultMaxEvidenceAge = 15 * time.Minute
	// DefaultDuplicateWindow is how long after a blocker is raised the same
	// question from the same agent is taken for a repeat of it.
	DefaultDuplicateWindow = time.Hour
)

// ErrStaleEvidence is returned for a blocker whose evidence is older than
// Checks.MaxEvidenceAge. Its message asks the agent to recheck its last step
// and raise the blocker again with what it sees now.
var ErrStaleEvidence = errors.New("blocker: stale evidence")

// Checks are the checks a blocker passes before it is recorded, and so
// before anyone sees it: its evidence must be fresh, and it must not repeat a
// blocker the same agent raised that is still open. A zero field takes its
// default.
type Checks struct {
	// MaxEvidenceAge is how long before now each piece of evidence may have
	// been seen; DefaultMaxEvidenceAge when zero.
	MaxEvidenceAge time.Duration
	// DuplicateWindow is how long after an earlier blocker was raised a new
	// one can repeat it; DefaultDuplicateWindow when zero.
	DuplicateWindow time.Duration
}

func (c Checks) withDefaults() Checks {
	if c.MaxEvidenceAge <= 0 {
		c.MaxEvidenceAge = DefaultMaxEvidenceAge
	}
	if c.DuplicateWindow <= 0 {
		c.DuplicateWindow = DefaultDuplicateWindow
	}
	return c
}

// fresh returns an error matching ErrStaleEvidence when any of b's evidence
// was seen more than MaxEvidenceAge before now. The message names the first
// such piece by its index and holds none of its text.
func (c Checks) fresh(b Blocker, now time.Time) error {
	for i, ev := range b.Evidence {
		if age := now.Sub(ev.SeenAt); age > c.MaxEvidenceAge {
			return fmt.Errorf("%w: evidence[%d] was seen %v ago, over the %v a blocker's evidence may be: "+
				"recheck your last step, then raise the blocker again with what you see now",
				ErrStaleEvidence, i, age.Round(time.Second), c.MaxEvidenceAge)
		}
	}
	return nil
}

// duplicate reports whether b repeats earlier: the same customer and agent,
// the same kind and repository, the same question and the same options in any
// order, once masked, while earlier is still open at now. Its session, level, deadline, what it holds
// up and its evidence may differ: the person would be asked the same thing.
func (c Checks) duplicate(b, earlier Blocker, now time.Time) bool {
	return c.open(earlier, now) && b.Customer == earlier.Customer && b.Agent == earlier.Agent &&
		b.Kind == earlier.Kind && b.Repo == earlier.Repo && b.Question == earlier.Question && sameOptions(b.Options, earlier.Options)
}

// open reports whether b may still be repeated at now: its deadline, if
// any, has not come, and it was raised less than DuplicateWindow before now.
// An answered blocker is not open either; the view leaves it out first.
func (c Checks) open(b Blocker, now time.Time) bool {
	if !b.Deadline.IsZero() && !now.Before(b.Deadline) {
		return false
	}
	return now.Sub(b.RaisedAt) < c.DuplicateWindow
}

// sameOptions reports whether a and b hold the same strings, in any order. The
// options of a blocker hold no repeats, so a sorted comparison is enough.
func sameOptions(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
