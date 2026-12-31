package lease

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Lines per commit by kind of step: the mean over every commit, and the
// median over commits, each taking its release's lines per commit. A claim
// with a count missing, or no commits, is left out, never read as zero.
func TestChangeSizes(t *testing.T) {
	v := NewView()
	claims := []struct {
		kind   string
		change Change
	}{
		{"test", Change{Commits: count(1), LinesAdded: count(10), LinesRemoved: count(0)}},  // 10 per commit
		{"test", Change{Commits: count(2), LinesAdded: count(50), LinesRemoved: count(10)}}, // 30 per commit, twice
		{"test", Change{Commits: count(1), LinesAdded: count(100)}},                         // lines removed missing
		{"test", Change{Commits: count(0), LinesAdded: count(0), LinesRemoved: count(0)}},   // no commits
		{"test", Change{LinesAdded: count(7), LinesRemoved: count(1)}},                      // commits missing
		{"build", Change{Commits: count(4), LinesAdded: count(300), LinesRemoved: count(100)}},
	}
	at := t0
	for i, c := range claims {
		id := string(rune('a' + i))
		step := testStep()
		step.Kind = c.kind
		at = at.Add(time.Second)
		applyAll(t, v, []eventlog.Event{
			requested(buildBot(), id, step, Amounts{}, "", at),
			released(acme, "agent:build-bot", id, ReasonReleased, Amounts{}, at),
			changeClaimed(acme, "agent:build-bot", id, c.change, 0, at),
		})
	}
	got := v.ChangeSizes()
	want := []ChangeSize{
		{Kind: "build", Releases: 1, Commits: 4, Mean: 100, Median: 100},
		{Kind: "test", Releases: 2, Commits: 3, Mean: 70.0 / 3, Median: 30},
	}
	if len(got) != len(want) {
		t.Fatalf("ChangeSizes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ChangeSizes[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if NewView().ChangeSizes() == nil || len(NewView().ChangeSizes()) != 0 {
		t.Error("an empty view has change sizes")
	}
}
