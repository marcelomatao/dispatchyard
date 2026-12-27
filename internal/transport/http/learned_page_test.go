package httptransport

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const learnedOfLocal = "/board/learned?customer=local"

// learnedStep is the step whose size the tests learn: its command has two
// lines.
var learnedStep = []string{"test", "acme/shop", "make <b>check</b>\n\tmake \"race\""}

// asSent is a field's value as a browser sends it in a form: with every line
// break as CR LF.
func asSent(v string) string {
	return strings.ReplaceAll(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(v), "\n", "\r\n")
}

// learn puts version after+1 of a test's size in force for customer local,
// from runs.
func (w *world) learn(t *testing.T, after, runs int, gib uint64) {
	t.Helper()
	n := learned.New{Of: learnedStep, Data: lease.Room{MemoryBytes: gib << 30, DiskBytes: 5 << 30},
		Runs: runs, Why: "a reason", After: after}
	if put, err := w.board.Learned.(*learned.Service).Put(t.Context(), "local", lease.SizesLoop, []learned.New{n}); err != nil || put != 1 {
		t.Fatalf("Put = %d, %v", put, err)
	}
}

// The page shows each value with how much stands behind it, a weak one as
// weak, and an admin, but nobody else, can go back version by version.
func TestLearnedPage(t *testing.T) {
	w := newWorld(t)
	w.board.LearnedUsed = lease.Policy{LearnedSizes: []string{"test"}}.UsesLearned
	if text := textOf(w.okPage(t, aViewerNow, learnedOfLocal).byID("nothing-learned")); !strings.Contains(text, "Nothing yet") {
		t.Errorf("with nothing learned: %s", text)
	}
	w.learn(t, 0, 10, 2)
	text := textOf(w.okPage(t, anAdminNow, learnedOfLocal).byID("learned-1"))
	for _, says := range []string{"make <b>check</b>", "2.0 GiB of memory and 5.0 GiB of disk", "10 runs weak", "a reason", "Version 1", "In use.", "nothing, so the fixed value"} {
		if !strings.Contains(text, says) {
			t.Errorf("the first version lacks %q: %s", says, text)
		}
	}
	w.learn(t, 1, 50, 3)
	if text := textOf(w.okPage(t, anAdminNow, learnedOfLocal).byID("learned-1")); strings.Contains(text, "weak") || !strings.Contains(text, "50 runs") ||
		!strings.Contains(text, "Before it: 2.0 GiB") {
		t.Errorf("the second version: %s", text)
	}
	for name, who := range map[string]fakeSignIn{"a viewer": aViewerNow, "an operator": anOperatorNow} {
		if p := w.okPage(t, who, learnedOfLocal); len(elements(p.byID("learned-1"), "form")) != 0 {
			t.Errorf("%s has a form", name)
		}
		form := url.Values{"loop": {"sizes"}, "of": {`["test","acme/shop","make"]`}, "version": {"2"}}
		if code := w.post(t, who, "/board/learned/rollback?customer=local", form); code != http.StatusForbidden {
			t.Errorf("%s rolled back: %d", name, code)
		}
	}
	back := func() {
		t.Helper()
		f := elements(w.okPage(t, anAdminNow, learnedOfLocal).byID("learned-1"), "form")[0]
		form := url.Values{}
		for _, in := range elements(f, "input") {
			form.Add(attr(in, "name"), asSent(attr(in, "value")))
		}
		if rec := w.serve(t, anAdminNow, http.MethodPost, attr(f, "action"), form, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != learnedOfLocal {
			t.Fatalf("roll back = %d:\n%s", rec.Code, rec.Body)
		}
		if rec := w.serve(t, anAdminNow, http.MethodPost, attr(f, "action"), form, nil); rec.Code != http.StatusConflict {
			t.Errorf("the same form again = %d, want 409", rec.Code)
		}
	}
	back()
	if text := textOf(w.okPage(t, aViewerNow, learnedOfLocal).byID("learned-1")); !strings.Contains(text, "2.0 GiB") || !strings.Contains(text, "rolled a version back on") {
		t.Errorf("after one rollback: %s", text)
	}
	back()
	p := w.okPage(t, anAdminNow, learnedOfLocal)
	if text := textOf(p.byID("learned-1")); !strings.Contains(text, "nothing: every version was rolled back") || len(elements(p.byID("learned-1"), "form")) != 0 {
		t.Errorf("after both: %s", text)
	}
}

func TestLearnedPageRefuses(t *testing.T) {
	w := newWorld(t)
	for name, form := range map[string]url.Values{"a version that is no number": {"loop": {"sizes"}, "of": {"x"}, "version": {"x"}},
		"a key that is no JSON": {"loop": {"sizes"}, "of": {"test"}, "version": {"1"}}, "nothing": nil} {
		if code := w.post(t, anAdminNow, "/board/learned/rollback?customer=local", form); code != http.StatusConflict {
			t.Errorf("%s = %d, want 409", name, code)
		}
	}
	w.board.LearnedUsed = nil
	w.learn(t, 0, 1, 2)
	if text := textOf(w.okPage(t, aViewerNow, learnedOfLocal).byID("learned-1")); !strings.Contains(text, "Not in use") || !strings.Contains(text, "1 run weak") {
		t.Errorf("a size that is not used: %s", text)
	}
	w.board.Learned = nil
	if rec := w.serve(t, aViewerNow, http.MethodGet, learnedOfLocal, nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d", rec.Code)
	}
}
