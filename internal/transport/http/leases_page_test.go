package httptransport

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// holder registers a session of build-bot of customer "local" and returns
// it as a lease holder.
func (w *world) holder(t *testing.T) lease.Holder {
	t.Helper()
	return lease.Holder{Customer: "local", SessionID: w.register(t, "local", "build-bot", ""), Agent: "build-bot", Owner: "ana@example.test"}
}

// The leases page shows the queue in order, with each step's place and
// why it waits; the leases that hold room; and those released, with the
// size of their change.
func TestLeasesPage(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	h := w.holder(t)
	request := func(step lease.Step) lease.Lease {
		t.Helper()
		l, err := w.leases.Request(ctx, h, step, lease.Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		w.clock.Advance(time.Second)
		return l
	}
	low := request(lease.Step{Kind: "test", Repo: "acme/app", Command: "make check", Urgency: "low"})
	high := request(lease.Step{Kind: "build", Repo: "acme/app", Command: "make", Urgency: "high"})
	held := request(lease.Step{Kind: "render", Repo: "acme/app", Command: "make video"})
	if _, err := w.leases.Grant(ctx, "local", held.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	done := request(lease.Step{Kind: "test", Repo: "acme/app", Command: "go test"})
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
	if want := []string{"lease-" + high.ID, "lease-" + low.ID}; !slices.Equal(places, want) {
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

// When a lease's agent goes silent, its owner is asked on the page, and
// the owner answers: keep the lease, or release it. Another operator may
// not, unless cleared for level D blockers; a viewer may not, and a lease
// that moved on is refused.
func TestLeasesPageAnswersForTheOwner(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	if err := w.resources.ReportMachine(ctx, "local", "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib},
		Disk: resource.Amount{Total: 1000 * gib, Free: 600 * gib},
	}); err != nil {
		t.Fatal(err)
	}
	h := w.holder(t)
	var ids []string
	for range 2 {
		l, err := w.leases.Request(ctx, h, lease.Step{Kind: "test", Repo: "r", Command: "c"}, lease.Amounts{})
		if err != nil || l.State != lease.Granted {
			t.Fatalf("request: %+v, %v", l, err)
		}
		ids = append(ids, l.ID)
	}
	w.clock.Advance(time.Hour)
	if _, err := agentsession.NewSweeper(w.store, agentsession.SweeperOptions{Clock: w.clock.Now,
		Customers: []eventlog.CustomerID{"local"}}).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := w.leases.AskOwners(ctx, "local"); err != nil || n != 2 {
		t.Fatalf("asked %d owners, %v", n, err)
	}

	p := w.okPage(t, anOperatorNow, "/board/leases?customer=local")
	if text := textOf(p.byID("lease-" + ids[0])); !strings.Contains(text, lease.ReasonSilent) {
		t.Errorf("the asked lease's row: %s", text)
	}
	forms := postForms(p)
	keep, release := "/board/leases/"+ids[0]+"/keep?customer=local", "/board/leases/"+ids[1]+"/release?customer=local"
	if forms[keep] != anOperatorNow.session.FormToken || forms[release] != anOperatorNow.session.FormToken {
		t.Fatalf("the page's forms: %v", forms)
	}
	form := url.Values{"token": {anOperatorNow.session.FormToken}}
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	bo := person("bo@example.test", []string{"dy-operators"}, boardNow)
	if forms := postForms(w.okPage(t, bo, "/board/leases?customer=local")); forms[keep] != "" || forms[release] != "" {
		t.Errorf("another operator's page offers the owner's answers: %v", forms)
	}
	if rec := w.serve(t, bo, http.MethodPost, keep, url.Values{"token": {bo.session.FormToken}}, same); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "owner") {
		t.Errorf("another operator's answer: %d, want 403 naming the owner: %s", rec.Code, rec.Body)
	}
	lead := person("cy@example.test", []string{"dy-leads"}, boardNow)
	if forms := postForms(w.okPage(t, lead, "/board/leases?customer=local")); forms[keep] != lead.session.FormToken {
		t.Errorf("a level D operator's page does not offer the answers: %v", forms)
	}
	if rec := w.serve(t, aViewerNow, http.MethodPost, keep, url.Values{"token": {aViewerNow.session.FormToken}}, same); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer's answer: %d, want 403", rec.Code)
	}
	for _, target := range []string{keep, release} {
		if rec := w.serve(t, anOperatorNow, http.MethodPost, target, form, same); rec.Code != http.StatusSeeOther {
			t.Fatalf("POST %s = %d: %s", target, rec.Code, rec.Body)
		}
	}
	var kept, released lease.Lease
	if err := w.leases.Read(ctx, "local", func(v *lease.View) { kept, _ = v.Lease(ids[0]); released, _ = v.Lease(ids[1]) }); err != nil {
		t.Fatal(err)
	}
	if kept.Asked != "" || kept.State != lease.Granted || released.State != lease.Released || released.Reason != lease.ReasonOwner {
		t.Errorf("kept %+v; released %+v", kept, released)
	}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, keep, form, same); rec.Code != http.StatusConflict {
		t.Errorf("a second answer: %d, want 409", rec.Code)
	}
	// The kept lease's owner is no longer asked: its agent's, not the
	// owner's, to release.
	if rec := w.serve(t, anOperatorNow, http.MethodPost, "/board/leases/"+ids[0]+"/release?customer=local", form, same); rec.Code != http.StatusConflict {
		t.Errorf("a release of a lease whose owner is not asked: %d, want 409", rec.Code)
	}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, "/board/leases/lse_nope/keep?customer=local", form, same); rec.Code != http.StatusNotFound {
		t.Errorf("no such lease: %d, want 404", rec.Code)
	}
}

// A change far larger than usual asks for a person's review on the page.
func TestLeasesPageMarksAnUnusuallyLargeChange(t *testing.T) {
	w := newWorld(t)
	step := lease.Step{Kind: "test", Repo: "shop", Command: "make check"}
	if _, err := w.board.Learned.(*learned.Service).Put(t.Context(), "local", lease.ChangesLoop, []learned.New{{Of: lease.UsualOf(step),
		Data: lease.ChangeUsual{Median: 10, P95: 300}, Runs: 40}}); err != nil {
		t.Fatal(err)
	}
	h := lease.Holder{Customer: "local", SessionID: w.register(t, "local", "build-bot", ""), Agent: "build-bot", Owner: "ana"}
	for lines, marked := range map[uint64]bool{200: false, 5000: true} {
		l, err := w.leases.Request(t.Context(), h, step, lease.Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		none := uint64(0)
		if _, err := w.leases.Release(t.Context(), h, l.ID, lease.Amounts{}, lease.Change{LinesAdded: &lines, LinesRemoved: &none}); err != nil {
			t.Fatal(err)
		}
		text := textOf(w.okPage(t, aViewerNow, "/board/leases?customer=local").byID("lease-" + l.ID))
		if strings.Contains(text, "95% of its kind stay within 300 lines. A person should review it.") != marked {
			t.Errorf("a change of %d lines: %s", lines, text)
		}
	}
}
