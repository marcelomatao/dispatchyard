package httptransport

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// lead is an operator up to level D who signed in at.
func lead(at time.Time) fakeSignIn {
	return person("lee@example.test", []string{"dy-leads"}, at)
}

// answerForm returns the values the answer form on p posts, with option
// chosen, or fails when p has no such form.
func answerForm(t *testing.T, p page, action, option, reason string) url.Values {
	t.Helper()
	var form *page
	for _, f := range p.all("form") {
		if attr(f, "method") == "post" && attr(f, "action") == action {
			form = &page{root: f}
		}
	}
	if form == nil {
		t.Fatalf("no form posting to %s:\n%s", action, p.text())
	}
	v := url.Values{}
	for _, in := range form.all("input") {
		switch attr(in, "type") {
		case "hidden":
			v.Set(attr(in, "name"), attr(in, "value"))
		case "radio":
			if attr(in, "value") == option {
				v.Set(attr(in, "name"), option)
			}
		}
	}
	if v.Get("option") != option {
		t.Fatalf("the form offers no option %q", option)
	}
	v.Set("reason", reason)
	return v
}

// recorded returns customer local's answer to id, or fails.
func (w *world) recorded(t *testing.T, id string) answer.Recorded {
	t.Helper()
	rec, err := w.answers.Recorded(t.Context(), "local", id)
	if err != nil {
		t.Fatalf("no answer recorded to %s: %v", id, err)
	}
	return rec
}

// checkUnanswered fails when id has an answer.
func (w *world) checkUnanswered(t *testing.T, id string) {
	t.Helper()
	if _, err := w.answers.Recorded(t.Context(), "local", id); !errors.Is(err, answer.ErrNotAnswered) {
		t.Errorf("blocker %s: Recorded = %v, want it unanswered", id, err)
	}
}

// The form shows the blocker's question and options, and carries the
// session's form token.
func TestAnswerFormShowsTheBlocker(t *testing.T) {
	w := newWorld(t)
	repo := "acme/prod"
	id := w.raise(t, "local", blocker.Input{
		Question: "Roll back <b>now</b>?", Options: []string{"roll back", `keep "it"`}, Level: "C", Repo: &repo,
	})
	target := "/board/blockers/" + id + "/answer?customer=local"
	p := w.okPage(t, anOperatorNow, target)
	if got := detailOf(t, p, "question"); got != "Roll back <b>now</b>?" {
		t.Errorf("#question = %q", got)
	}
	if got := detailOf(t, p, "repo"); got != repo {
		t.Errorf("#repo = %q, want %q", got, repo)
	}
	v := answerForm(t, p, target, `keep "it"`, "")
	if v.Get("token") != "form-token-of-ana@example.test" {
		t.Errorf("the form's token = %q, want the session's", v.Get("token"))
	}
	var named []string
	for _, n := range p.all("textarea") {
		named = append(named, attr(n, "name"))
	}
	if strings.Join(named, " ") != "text reason" {
		t.Errorf("the form's text fields = %v, want text and reason", named)
	}
}

// Answering records the answer as the signed-in person, with their
// sign-in, and goes back to the blocker's page.
func TestAnswerFormRecordsTheAnswer(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "D", "Ship it?", time.Hour)
	signedIn := boardNow.Add(-5 * time.Minute)
	target := "/board/blockers/" + id + "/answer?customer=local"
	form := answerForm(t, w.okPage(t, lead(signedIn), target), target, "yes", "the tests pass")
	form.Set("text", "ship after lunch")

	rec := w.serve(t, lead(signedIn), http.MethodPost, target, form, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board/blockers/"+id+"?customer=local" {
		t.Fatalf("POST %s = %d to %q:\n%s", target, rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	got := w.recorded(t, id)
	a := got.Answer
	if a.Option != "yes" || a.Text != "ship after lunch" || got.Reason != "the tests pass" ||
		a.By.Name != "lee@example.test" || a.By.Issuer != "https://id.example.test" || a.By.Subject != "lee" ||
		a.SignIn != (answer.SignIn{Method: answer.OIDC, At: signedIn}) || !a.AnsweredAt.Equal(boardNow) {
		t.Errorf("recorded %+v", got)
	}
	again := w.serve(t, lead(signedIn), http.MethodPost, target, form, nil)
	if again.Code != http.StatusConflict {
		t.Errorf("answering again = %d, want 409", again.Code)
	}
}

// For levels C and D, a sign-in older than ten minutes sends the person to
// sign in again with max_age, coming back to the form; levels A and B
// take it.
func TestAnswerFormNeedsAFreshSignInForCAndD(t *testing.T) {
	w := newWorld(t)
	b := w.raiseSimple(t, "B", "Rerun?", 0)
	d := w.raiseSimple(t, "D", "Ship it?", 0)
	stale := lead(boardNow.Add(-11 * time.Minute))
	fresh := lead(boardNow)

	formD := "/board/blockers/" + d + "/answer?customer=local"
	want := oidc.LoginURL(formD, 10*time.Minute)
	if rec := w.get(t, stale, formD); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Errorf("GET the form for D, signed in 11 minutes ago = %d to %q, want 303 to %q",
			rec.Code, rec.Header().Get("Location"), want)
	}
	if !strings.Contains(want, "max_age=600") {
		t.Errorf("the sign-in %q does not ask for max_age", want)
	}
	// A form opened while the sign-in was fresh and posted once it is not
	// records nothing and sends the person to sign in, back to the form.
	form := answerForm(t, w.okPage(t, fresh, formD), formD, "yes", "the tests pass")
	if rec := w.serve(t, stale, http.MethodPost, formD, form, nil); rec.Code != http.StatusSeeOther ||
		rec.Header().Get("Location") != want {
		t.Errorf("POST for D, signed in 11 minutes ago = %d to %q, want 303 to %q",
			rec.Code, rec.Header().Get("Location"), want)
	}
	w.checkUnanswered(t, d)

	formB := "/board/blockers/" + b + "/answer?customer=local"
	form = answerForm(t, w.okPage(t, stale, formB), formB, "yes", "flaky")
	if rec := w.serve(t, stale, http.MethodPost, formB, form, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("POST for B, signed in 11 minutes ago = %d, want it answered", rec.Code)
	}
	w.recorded(t, b)

	w.board.FreshSignIn = time.Hour
	w.okPage(t, stale, formD)
}

// A post without the session's form token, or from another site, records
// nothing.
func TestAnswerFormRefusesForgedPosts(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	target := "/board/blockers/" + id + "/answer?customer=local"
	good := answerForm(t, w.okPage(t, anOperatorNow, target), target, "yes", "why not")
	without := func(edit func(url.Values)) url.Values {
		v := url.Values{}
		for k, vs := range good {
			v[k] = append([]string(nil), vs...)
		}
		edit(v)
		return v
	}
	noToken := person("ana@example.test", []string{"dy-operators"}, boardNow)
	noToken.session.FormToken = ""
	for _, tc := range []struct {
		name   string
		who    fakeSignIn
		form   url.Values
		header http.Header
	}{
		{"no token", anOperatorNow, without(func(v url.Values) { v.Del("token") }), nil},
		{"another token", anOperatorNow, without(func(v url.Values) { v.Set("token", "form-token-of-someone") }), nil},
		{"the token in the address only", anOperatorNow, without(func(v url.Values) { v.Del("token") }), nil},
		{"a session with no token", noToken, without(func(v url.Values) { v.Set("token", "") }), nil},
		{"from another site", anOperatorNow, good, http.Header{"Sec-Fetch-Site": {"cross-site"}}},
		{"from another origin", anOperatorNow, good, http.Header{"Origin": {"https://evil.example"}}},
	} {
		target := target
		if tc.name == "the token in the address only" {
			target += "&token=" + url.QueryEscape(good.Get("token"))
		}
		rec := w.serve(t, tc.who, http.MethodPost, target, tc.form, tc.header)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: POST = %d, want 403", tc.name, rec.Code)
		}
	}
	w.checkUnanswered(t, id)
	if rec := w.serve(t, anOperatorNow, http.MethodPost, target, good, http.Header{"Sec-Fetch-Site": {"same-origin"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("the same post from the board = %d, want 303", rec.Code)
	}
}

func TestAnswerFormRefusals(t *testing.T) {
	w := newWorld(t)
	c := w.raiseSimple(t, "C", "Roll back?", 0)
	d := w.raiseSimple(t, "D", "Ship it?", 0)
	answered := w.raiseSimple(t, "C", "Tag it?", 0)
	w.answerAs(t, answered)
	late := w.raiseSimple(t, "C", "Open the gate?", time.Minute)
	w.clock.Advance(time.Minute)
	formOf := func(id string) string { return "/board/blockers/" + id + "/answer?customer=local" }
	admin := person("root@example.test", []string{"dy-admins"}, boardNow)
	for _, tc := range []struct {
		name string
		who  fakeSignIn
		id   string
		want int
	}{
		{"a viewer", aViewerNow, c, http.StatusForbidden},
		{"an admin", admin, c, http.StatusForbidden},
		{"an operator up to C, at D", anOperatorNow, d, http.StatusForbidden},
		{"an answered blocker", anOperatorNow, answered, http.StatusConflict},
		{"a blocker past its deadline", anOperatorNow, late, http.StatusConflict},
		{"an unknown blocker", anOperatorNow, "blk_nope", http.StatusNotFound},
	} {
		if rec := w.get(t, tc.who, formOf(tc.id)); rec.Code != tc.want {
			t.Errorf("%s: GET the form = %d, want %d", tc.name, rec.Code, tc.want)
		}
		form := url.Values{"token": {tc.who.session.FormToken}, "option": {"yes"}, "reason": {"r"}}
		if rec := w.serve(t, tc.who, http.MethodPost, formOf(tc.id), form, nil); rec.Code != tc.want {
			t.Errorf("%s: POST = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	w.checkUnanswered(t, d)

	// An answer the service refuses as invalid shows the form again with
	// what was written and why.
	form := url.Values{"token": {anOperatorNow.session.FormToken}, "option": {"maybe"}, "reason": {"my reason <i>"}}
	rec := w.serve(t, anOperatorNow, http.MethodPost, formOf(c), form, nil)
	p := parsePage(t, rec.Body.String())
	if rec.Code != http.StatusBadRequest || !strings.Contains(detailOf(t, p, "form-error"), "option") {
		t.Errorf("an option the blocker does not offer = %d:\n%s", rec.Code, rec.Body)
	}
	if reason := p.byID("reason"); reason == nil || textOf(reason) != "my reason <i>" {
		t.Errorf("the form does not keep the reason written:\n%s", rec.Body)
	}
	empty := url.Values{"token": {anOperatorNow.session.FormToken}}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, formOf(c), empty, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("neither an option nor a text = %d, want 400", rec.Code)
	}
	w.checkUnanswered(t, c)
}

// A person who may answer a blocker may overrule its answer, whoever gave
// it, from its page, on the form's token and a fresh sign-in like an answer,
// and only the answer they read.
func TestReverseForm(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Ship it?", time.Hour)
	page := "/board/blockers/" + id + "?customer=local"
	target := "/board/blockers/" + id + "/reverse?customer=local"
	if rec := w.get(t, anOperatorNow, target); rec.Code != http.StatusConflict {
		t.Errorf("the form with no answer to overrule = %d, want 409", rec.Code)
	}
	w.answerAs(t, id)
	if w.okPage(t, aViewerNow, page).byID("reverse-link") != nil {
		t.Error("a viewer is offered to overrule")
	}
	if link := w.okPage(t, anOperatorNow, page).byID("reverse-link"); link == nil || attr(link, "href") != target {
		t.Fatal("the page does not offer an operator to overrule")
	}
	p := w.okPage(t, anOperatorNow, target)
	if was := detailOf(t, p, "was"); !strings.Contains(was, "yes") || !strings.Contains(was, "ana@example.test (person)") {
		t.Errorf("the form shows %q, want the answer it overrules", was)
	}
	form := answerForm(t, p, target, "no", "the tests ran on another branch")

	if rec := w.serve(t, aViewerNow, http.MethodPost, target, form, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer's post = %d, want 403", rec.Code)
	}
	forged := url.Values{"option": {"no"}, "answer": form["answer"]}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, target, forged, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a post without the token = %d, want 403", rec.Code)
	}
	stale := lead(boardNow.Add(-11 * time.Minute))
	stale.session.FormToken = form.Get("token")
	if rec := w.serve(t, stale, http.MethodPost, target, form, nil); rec.Header().Get("Location") != oidc.LoginURL(target, 10*time.Minute) {
		t.Errorf("an old sign-in = %d to %q, want to sign in and back to the form", rec.Code, rec.Header().Get("Location"))
	}
	same := url.Values{"token": form["token"], "answer": form["answer"], "option": {"yes"}}
	if rec := w.serve(t, anOperatorNow, http.MethodPost, target, same, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("the answer it has already = %d, want 400", rec.Code)
	}
	if got := w.recorded(t, id); got.Answer.Option != "yes" {
		t.Fatalf("a refused post recorded %+v", got)
	}

	if rec := w.serve(t, anOperatorNow, http.MethodPost, target, form, nil); rec.Code != http.StatusSeeOther ||
		rec.Header().Get("Location") != page {
		t.Fatalf("POST = %d to %q:\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if got := w.recorded(t, id); got.Answer.Option != "no" || got.Reason != "the tests ran on another branch" {
		t.Errorf("recorded %+v", got)
	}
	if w.okPage(t, aViewerNow, page).byID("overruled") == nil {
		t.Error("the page does not say that the answer was overruled")
	}
	// The form still open in another tab names the answer that is gone.
	form.Set("option", "yes")
	if rec := w.serve(t, anOperatorNow, http.MethodPost, target, form, nil); rec.Code != http.StatusConflict {
		t.Errorf("overruling an answer that is gone = %d, want 409", rec.Code)
	}
}
