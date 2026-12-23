package httptransport

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// holder registers a session of build-bot of customer "local" and returns
// it as a lease holder.
func (w *world) holder(t *testing.T) lease.Holder {
	t.Helper()
	return lease.Holder{Customer: "local", SessionID: w.register(t, "local", "build-bot", ""), Agent: "build-bot", Owner: "ana"}
}

// The leases page shows the queue in order, with each step's place and
// why it waits; the leases that hold room; and those released, with the
// size of their change.
func TestLeasesPage(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	h := w.holder(t)
	low, _ := w.leases.Request(ctx, h, lease.Step{Kind: "test", Repo: "acme/app", Command: "make check", Urgency: "low"}, lease.Amounts{})
	w.clock.Advance(time.Second)
	high, _ := w.leases.Request(ctx, h, lease.Step{Kind: "build", Repo: "acme/app", Command: "make", Urgency: "high"}, lease.Amounts{})
	w.clock.Advance(time.Second)
	held, _ := w.leases.Request(ctx, h, lease.Step{Kind: "render", Repo: "acme/app", Command: "make video"}, lease.Amounts{})
	if _, err := w.leases.Grant(ctx, "local", held.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	done, _ := w.leases.Request(ctx, h, lease.Step{Kind: "test", Repo: "acme/app", Command: "go test"}, lease.Amounts{})
	if _, err := w.leases.Grant(ctx, "local", done.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	commits, added, removed := uint64(2), uint64(30), uint64(10)
	if _, err := w.leases.Release(ctx, h, done.ID, lease.Amounts{}, lease.Change{Commits: &commits, LinesAdded: &added,
		LinesRemoved: &removed}); err != nil {
		t.Fatal(err)
	}

	p := w.okPage(t, aViewerNow, "/board/leases?customer=local")
	var places []string
	for _, row := range p.all("tr") {
		if id := attr(row, "id"); id == "lease-"+high.ID || id == "lease-"+low.ID {
			places = append(places, id)
		}
	}
	if want := []string{"lease-" + high.ID, "lease-" + low.ID}; !slices.Equal(places[:2], want) {
		t.Errorf("the queue's rows: %v, want the urgent step first: %v", places, want)
	}
	for id, wants := range map[string][]string{
		high.ID: {"1", "build-bot", "build", "high", "make", "no machine has reported its room"},
		low.ID:  {"2", "test", "low", "make check"},
		held.ID: {"render", "builder-1", "granted", "make video"},
		done.ID: {"released", "2 commits, +30 −10 lines, ? files"},
	} {
		row := p.byID("lease-" + id)
		if row == nil {
			t.Fatalf("no row for %s:\n%s", id, p.text())
		}
		for _, want := range wants {
			if !strings.Contains(textOf(row), want) {
				t.Errorf("%s's row does not show %q: %s", id, want, textOf(row))
			}
		}
	}
	if !strings.Contains(textOf(p.byID("changes")), "test") || !strings.Contains(textOf(p.byID("changes")), "20.0") {
		t.Errorf("the change sizes: %s", textOf(p.byID("changes")))
	}
	if forms := postForms(p); len(forms) != 1 {
		t.Errorf("with no owner asked, the page posts %v; want sign-out only", forms)
	}
	var nav []string
	for _, a := range p.all("a") {
		nav = append(nav, attr(a, "href"))
	}
	if !slices.Contains(nav, "/board/leases?customer=local") {
		t.Errorf("the navigation has no link to the leases page: %v", nav)
	}
	if empty := w.okPage(t, aViewerNow, "/board/leases?customer=acme"); !strings.Contains(empty.text(), "No step is waiting") {
		t.Errorf("another customer's page: %s", empty.text())
	}
}
