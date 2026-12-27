package httptransport

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/grpc"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

const rulesOfLocal = "/board/rules?customer=local"

// ruleFile is a rule file with one rule, whose answer is answer.
func ruleFile(answer string) string {
	return `{"rules":[{"kind":"retry-flaky-test","repo":"acme/shop","options":["retry","stop"],"answer":"` + answer + `","reason":"One more run is cheap."}]}`
}

// post posts form with who's form token, and returns the status.
func (w *world) post(t *testing.T, who fakeSignIn, target string, form url.Values) int {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("token", who.session.FormToken)
	return w.serve(t, who, http.MethodPost, target, form, nil).Code
}

// press posts the form on p whose button says name within the element id,
// as it stands, and fails unless that goes back to the rules.
func (w *world) press(t *testing.T, who fakeSignIn, p page, id, name string) {
	t.Helper()
	el := p.byID(id)
	if el == nil {
		t.Fatalf("no #%s:\n%s", id, p.text())
	}
	for _, f := range elements(el, "form") {
		if bs := elements(f, "button"); len(bs) != 1 || textOf(bs[0]) != name {
			continue
		}
		form := url.Values{}
		for _, in := range elements(f, "input") {
			form.Set(attr(in, "name"), attr(in, "value"))
		}
		rec := w.serve(t, who, http.MethodPost, attr(f, "action"), form, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != rulesOfLocal {
			t.Fatalf("%s = %d to %q:\n%s", name, rec.Code, rec.Header().Get("Location"), rec.Body)
		}
		return
	}
	t.Fatalf("#%s has no button %q: %s", id, name, textOf(el))
}

// ruleID returns the id of customer local's only rule.
func (w *world) ruleID(t *testing.T) string {
	t.Helper()
	have, err := w.board.Rules.List(t.Context(), "local")
	if err != nil || len(have) != 1 {
		t.Fatalf("rules %+v, %v", have, err)
	}
	return have[0].ID
}

// An admin puts a rule file in, and an operator confirms it, replaces it,
// rolls it back and removes it.
func TestRulesPage(t *testing.T) {
	w := newWorld(t)
	if p := w.okPage(t, aViewerNow, rulesOfLocal); !strings.Contains(textOf(p.byID("rules-waiting")), "None.") || p.byID("add-rules") != nil {
		t.Errorf("no rules, to a viewer: %s", p.text())
	}
	if code := w.post(t, anAdminNow, rulesOfLocal, url.Values{"file": {ruleFile("retry")}}); code != http.StatusSeeOther {
		t.Fatalf("an admin's rule file = %d", code)
	}
	id := w.ruleID(t)
	waiting := "waiting-" + id
	for who, buttons := range map[string]int{"viewer": 0, "admin": 1, "operator": 2} {
		p := w.okPage(t, map[string]fakeSignIn{"viewer": aViewerNow, "admin": anAdminNow, "operator": anOperatorNow}[who], rulesOfLocal)
		el := p.byID(waiting)
		if el == nil {
			t.Fatalf("to a %s: the rule does not wait: %s", who, p.text())
		}
		if got := len(elements(el, "button")); got != buttons {
			t.Errorf("a %s has %d buttons, want %d", who, got, buttons)
		}
		for _, want := range []string{"retry-flaky-test", "acme/shop", "stop", "One more run is cheap.", "Proposed by root@example.test"} {
			if !strings.Contains(textOf(el), want) {
				t.Errorf("to a %s: the rule does not show %q: %s", who, want, textOf(el))
			}
		}
	}
	w.press(t, anOperatorNow, w.okPage(t, anOperatorNow, rulesOfLocal), waiting, "Confirm")

	if code := w.post(t, anOperatorNow, rulesOfLocal, url.Values{"file": {ruleFile("stop")}}); code != http.StatusSeeOther {
		t.Fatalf("a second version = %d", code)
	}
	p := w.okPage(t, anOperatorNow, rulesOfLocal)
	if !strings.Contains(textOf(p.byID(waiting)), "The rule in force now answers retry .") {
		t.Errorf("the second version: %s", textOf(p.byID(waiting)))
	}
	w.press(t, anOperatorNow, p, waiting, "Confirm")
	p = w.okPage(t, anOperatorNow, rulesOfLocal)
	force := "rule-" + id
	if text := textOf(p.byID(force)); !strings.Contains(text, "Version 2, confirmed by ana@example.test") ||
		!strings.Contains(text, "The version before it answers retry .") {
		t.Errorf("in force: %s", text)
	}
	if n := len(elements(w.okPage(t, anAdminNow, rulesOfLocal).byID(force), "button")); n != 1 {
		t.Errorf("an admin has %d buttons on a rule in force, want Remove alone", n)
	}
	for _, what := range []string{"rollback", "remove"} {
		// As from a page that was opened before the second version.
		if code := w.post(t, anOperatorNow, "/board/rules/"+id+"/"+what+"?customer=local", url.Values{"version": {"1"}}); code != http.StatusConflict {
			t.Errorf("%s of a version no longer in force = %d, want 409", what, code)
		}
	}
	w.press(t, anOperatorNow, p, force, "Roll back")
	p = w.okPage(t, anOperatorNow, rulesOfLocal)
	if text := textOf(p.byID(force)); !strings.Contains(text, "Version 1,") || strings.Contains(text, "before it") {
		t.Errorf("rolled back: %s", text)
	}
	w.press(t, anOperatorNow, p, force, "Remove")
	if p := w.okPage(t, anOperatorNow, rulesOfLocal); p.byID(force) != nil {
		t.Error("a removed rule is still shown")
	}

	if code := w.post(t, anOperatorNow, rulesOfLocal, url.Values{"file": {ruleFile("retry")}}); code != http.StatusSeeOther {
		t.Fatalf("proposed again = %d", code)
	}
	w.press(t, anOperatorNow, w.okPage(t, anOperatorNow, rulesOfLocal), waiting, "Reject")
	if p := w.okPage(t, anOperatorNow, rulesOfLocal); p.byID(waiting) != nil {
		t.Error("a rejected rule still waits")
	}
}

// What a rule says is shown as text, a file that is refused comes back with
// why, and nobody decides more than their roles let them.
func TestRulesPageRefuses(t *testing.T) {
	w := newWorld(t)
	bad := `{"rules":[{"kind":"x","repo":"<b>r</b>"}]}`
	rec := w.serve(t, anOperatorNow, http.MethodPost, rulesOfLocal, url.Values{"token": {anOperatorNow.session.FormToken}, "file": {bad}}, nil)
	p := parsePage(t, rec.Body.String())
	if rec.Code != http.StatusBadRequest || p.byID("form-error") == nil || strings.TrimSpace(textOf(p.byID("file"))) != bad || len(p.all("b")) != 0 {
		t.Errorf("a bad file = %d: %s", rec.Code, p.text())
	}
	hostile := `<img src=x onerror=alert(1)>`
	r := rules.Rule{Kind: "k", Repo: hostile, Options: []string{hostile, "no"}, Answer: hostile, Reason: hostile}
	admin := testRoles(t).Identity("root@example.test", []string{"dy-admins"})
	if _, err := w.board.Rules.Propose(t.Context(), admin, "local", []rules.Rule{r}); err != nil {
		t.Fatal(err)
	}
	p = w.okPage(t, aViewerNow, rulesOfLocal)
	if len(p.all("img")) != 0 || strings.Count(p.text(), hostile) != 4 {
		t.Errorf("a rule's text is not shown as it is: %s", p.text())
	}
	on := func(what string) string { return "/board/rules/" + w.ruleID(t) + "/" + what + "?customer=local" }
	v1 := func() url.Values { return url.Values{"version": {"1"}} }
	for _, c := range []struct {
		name, target string
		who          fakeSignIn
		form         url.Values
		want         int
	}{
		{"an admin confirms", on("confirm"), anAdminNow, v1(), http.StatusForbidden},
		{"a viewer rejects", on("reject"), aViewerNow, v1(), http.StatusForbidden},
		{"a viewer removes", on("remove"), aViewerNow, v1(), http.StatusForbidden},
		{"a viewer proposes", rulesOfLocal, aViewerNow, url.Values{"file": {ruleFile("retry")}}, http.StatusForbidden},
		{"a version that does not wait", on("confirm"), anOperatorNow, url.Values{"version": {"2"}}, http.StatusConflict},
		{"no version", on("confirm"), anOperatorNow, nil, http.StatusConflict},
		{"nothing to roll back to", on("rollback"), anOperatorNow, v1(), http.StatusConflict},
		{"no such rule", "/board/rules/rul_nope/confirm?customer=local", anOperatorNow, v1(), http.StatusNotFound},
		{"another customer's", "/board/rules/" + w.ruleID(t) + "/confirm?customer=acme", anOperatorNow, v1(), http.StatusNotFound},
	} {
		if code := w.post(t, c.who, c.target, c.form); code != c.want {
			t.Errorf("%s = %d, want %d", c.name, code, c.want)
		}
	}
	forged := url.Values{"token": {"another"}, "version": {"1"}}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, on("confirm"), forged, nil); rec.Code != http.StatusForbidden {
		t.Errorf("another session's token = %d, want 403", rec.Code)
	}
	if have, err := w.board.Rules.List(t.Context(), "local"); err != nil || have[0].InForce != nil {
		t.Errorf("a refused post put a rule in force: %+v, %v", have, err)
	}
	for _, target := range []string{rulesOfLocal, notesOfLocal} {
		if rec := serveWeb(t, aViewerNow, http.MethodGet, target, nil); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s on a broker with no log = %d, want 503", target, rec.Code)
		}
	}
}

// oneYes is a policy plugin that takes any text and chooses nothing.
type oneYes struct{ policyv1.PolicyClient }

func (oneYes) Check(context.Context, *policyv1.CheckRequest, ...grpc.CallOption) (*policyv1.CheckResponse, error) {
	return &policyv1.CheckResponse{}, nil
}

// A rule that decides by a policy shows the policy, as text.
func TestRulesPageShowsPolicies(t *testing.T) {
	w := newWorld(t)
	w.board.Rules = rules.NewService(w.store, w.keys, rules.Options{Clock: w.clock.Now, Policies: rules.Policies{"cedar": oneYes{}}})
	file := `{"rules":[{"kind":"k","repo":"r","options":["a","b"],"policy":{"language":"cedar","text":"permit(principal, action, resource) when { 1 < 2 };"}}]}`
	if code := w.post(t, anOperatorNow, rulesOfLocal, url.Values{"file": {file}}); code != http.StatusSeeOther {
		t.Fatalf("a policy = %d", code)
	}
	el := "waiting-" + w.ruleID(t)
	p := w.okPage(t, anOperatorNow, rulesOfLocal)
	if text := textOf(p.byID(el)); !strings.Contains(text, "Policy (cedar) permit(principal, action, resource) when { 1 < 2 };") || strings.Contains(text, "Answer") {
		t.Errorf("the rule: %s", text)
	}
	w.press(t, anOperatorNow, p, el, "Confirm")
	if code := w.post(t, anOperatorNow, rulesOfLocal, url.Values{"file": {strings.ReplaceAll(file, "1 < 2", "2 < 1")}}); code != http.StatusSeeOther {
		t.Fatalf("a second policy = %d", code)
	}
	if text := textOf(w.okPage(t, anOperatorNow, rulesOfLocal).byID(el)); !strings.Contains(text, "now answers what its cedar policy chooses") {
		t.Errorf("the second: %s", text)
	}
	unknown := strings.ReplaceAll(file, `"cedar"`, `"rego"`)
	if code := w.post(t, anOperatorNow, rulesOfLocal, url.Values{"file": {unknown}}); code != http.StatusBadRequest {
		t.Errorf("a language with no plugin = %d, want 400", code)
	}
}

// A rule that the broker proposed is shown with the questions it comes from,
// as text, or with links alone when they cannot be read.
func TestRulesPageShowsWhereAProposalComesFrom(t *testing.T) {
	w := newWorld(t)
	kind, repo := "retry-flaky-test", "acme/shop"
	session := w.register(t, "local", "build-bot", "")
	var ids []string
	for i := range rules.AnswersToPropose {
		ids = append(ids, w.raise(t, "local", blocker.Input{SessionID: session, Question: fmt.Sprintf("Run <b>test %d</b> again?", i),
			Options: []string{"yes", "no"}, Level: "A", Kind: &kind, Repo: &repo}))
		w.answerAs(t, ids[i])
	}
	rs := rules.NewService(w.store, w.keys, rules.Options{Clock: w.clock.Now})
	if n, err := rules.NewProposer(rs, w.answers).Sweep(t.Context(), "local"); n != 1 || err != nil {
		t.Fatalf("proposed %d, %v", n, err)
	}
	for _, reads := range []bool{true, false} {
		if !reads {
			w.board.Blockers = nil
		}
		el := w.okPage(t, anOperatorNow, rulesOfLocal).byID("waiting-" + w.ruleID(t))
		links := elements(el, "a")
		if len(links) != len(ids) || len(elements(el, "b")) != 0 {
			t.Fatalf("%d links, want %d: %s", len(links), len(ids), textOf(el))
		}
		for i, id := range ids {
			if textOf(links[i]) != id || attr(links[i], "href") != blockerHref("local", id) {
				t.Errorf("link %d is %q to %q, want %s", i, textOf(links[i]), attr(links[i], "href"), id)
			}
			if question := fmt.Sprintf("Run <b>test %d</b> again?", i); strings.Contains(textOf(el), question) != reads {
				t.Errorf("shows %q: %v, want %v", question, !reads, reads)
			}
		}
	}
}

const notesOfLocal = "/board/notes?customer=local"

// An operator who may answer level B writes the notes; everyone else who may
// read the board reads them.
func TestNotesPage(t *testing.T) {
	w := newWorld(t)
	who := map[string]fakeSignIn{"viewer": aViewerNow, "admin": anAdminNow, "operator": anOperatorNow}
	for name, s := range who {
		p := w.okPage(t, s, notesOfLocal)
		if form := p.byID("notes") != nil && len(p.all("textarea")) == 1; form != (name == "operator") {
			t.Errorf("the form is shown to a %s: %v", name, form)
		}
		if !strings.Contains(p.text(), "nothing confidential belongs in them") {
			t.Errorf("a %s is not told what to keep out of the notes", name)
		}
	}
	text := "Retry once.\n</textarea><script>alert(1)</script>"
	if code := w.post(t, anOperatorNow, notesOfLocal, url.Values{"version": {"0"}, "notes": {text}}); code != http.StatusSeeOther {
		t.Fatalf("written = %d", code)
	}
	for name, s := range who {
		p := w.okPage(t, s, notesOfLocal)
		if got := textOf(p.byID("notes")); got != strings.ReplaceAll(text, "\n", " ") || len(p.all("script")) != 1 {
			t.Errorf("a %s reads %q", name, got)
		}
		if !strings.Contains(textOf(p.byID("notes-by")), "Version 1, by ana@example.test") {
			t.Errorf("a %s does not see who wrote them", name)
		}
	}
	for name, c := range map[string]struct {
		who  fakeSignIn
		form url.Values
		want int
	}{
		"over newer ones":     {anOperatorNow, url.Values{"version": {"0"}, "notes": {"Late."}}, http.StatusConflict},
		"no version":          {anOperatorNow, url.Values{"notes": {"Late."}}, http.StatusConflict},
		"too long":            {anOperatorNow, url.Values{"version": {"1"}, "notes": {strings.Repeat("x", 20_001)}}, http.StatusBadRequest},
		"by an admin":         {anAdminNow, url.Values{"version": {"1"}, "notes": {"Say yes."}}, http.StatusForbidden},
		"up to level A alone": {person("al@example.test", []string{"dy-level-a"}, boardNow), url.Values{"version": {"1"}, "notes": {"Say yes."}}, http.StatusForbidden},
	} {
		if code := w.post(t, c.who, notesOfLocal, c.form); code != c.want {
			t.Errorf("%s = %d, want %d", name, code, c.want)
		}
	}
	if n, err := w.board.Notes.Read(t.Context(), "local"); err != nil || n.Text != text {
		t.Errorf("the notes are %+v, %v", n, err)
	}
}
