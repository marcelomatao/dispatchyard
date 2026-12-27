package httptransport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// mark is in every text and name of the customer acme in these tests.
const mark = "zebra"

// fill gives customer c something on every page, with word in each, and
// returns a blocker's id, a rule's and a lease's.
func (w *world) fill(t *testing.T, c eventlog.CustomerID, word string) (blockerID, ruleID, leaseID string) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, admin := t.Context(), role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	s := w.register(t, c, word+"-bot", word+" session")
	in := blockerInput("", "Shall "+word+" ship?")
	in.Level = "A"
	blockerID = w.raise(t, c, in)
	_, err := w.board.Rules.Propose(ctx, admin, c, []rules.Rule{{Kind: "k-" + word, Repo: word + "/shop", Options: []string{"a", "b"}, Answer: "a", Reason: word}})
	must(err)
	all, err := w.board.Rules.List(ctx, c)
	must(err)
	must(w.board.Notes.Write(ctx, testRoles(t).Identity("ana@example.test", []string{"dy-operators"}).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: boardNow}), c, 0, "Ask "+word+"."))
	must(w.resources.ReportMachine(ctx, c, "node:"+word, resource.Machine{Name: word + "-machine",
		Memory: resource.Amount{Total: 64 << 30, Free: 60 << 30}, Disk: resource.Amount{Total: 900 << 30, Free: 800 << 30}}))
	_, _, err = w.joins.MakeCode(ctx, c, "person:root@example.test", word+"-joining")
	must(err)
	l, err := w.leases.Request(ctx, lease.Holder{Customer: c, SessionID: s, Agent: word + "-bot", Owner: word + "@example.test"},
		lease.Step{Kind: "test", Repo: word + "/shop", Command: "make " + word}, lease.Amounts{})
	must(err)
	_, err = learned.NewService(w.store, w.clock.Now).Put(ctx, c, lease.SizesLoop, []learned.New{{Of: []string{"test", word + "/shop", "make " + word},
		Data: lease.Room{MemoryBytes: 1 << 30}, Runs: 40, Why: word}})
	must(err)
	return blockerID, all[0].ID, l.ID
}

// A person whose roles count for one customer sees and changes nothing of
// another's, on any page: not by naming it, alone or beside their own, not
// by naming nobody, and not by an id of the other's under their own name.
// The test takes every route there is, so a new page is in it.
func TestNoPageShowsAnotherCustomer(t *testing.T) {
	w := newWorld(t)
	ownBlocker, _, _ := w.fill(t, "local", "apple")
	blockerID, ruleID, leaseID := w.fill(t, "acme", mark)
	roles, err := role.NewMapping([]role.Grant{
		{Group: "viewers", Roles: []role.Role{role.Viewer, role.Auditor}, Customers: []string{"local"}},
		{Group: "operators", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelD, Customers: []string{"local"}},
		{Group: "admins", Roles: []role.Role{role.Admin}, Customers: []string{"local"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	head := func() eventlog.Anchor {
		t.Helper()
		h, err := w.store.Head(t.Context(), "acme")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	before := head()
	stream := NewEventsHandler(EventsOptions{Log: w.store, Customers: w.board.Customers.(*customer.Service)})
	b := w.board
	for _, group := range []string{"viewers", "operators", "admins"} {
		who := person(group+"@example.test", []string{group}, boardNow)
		h := NewWebHandler(who, roles, b, WithLive(stream))
		_, patterns := newWebMux(who, roles, b, WithLive(stream))
		tried := 0
		for _, pattern := range patterns {
			method, path, _ := strings.Cut(pattern, " ")
			if !strings.HasPrefix(path, "/board") {
				continue // the sign-in routes, the static files and the API's stream
			}
			tried++
			for _, id := range []string{blockerID, ruleID, leaseID} {
				at := strings.ReplaceAll(path, "{id}", id)
				for _, q := range []string{"customer=acme", "customer=local&customer=acme", "customer=acme&customer=local", "customer=local", "", "customer="} {
					if strings.HasSuffix(path, livePath) {
						q += "&view=leases&after=" + url.QueryEscape(cursor{"acme": 1}.String())
					}
					form := url.Values{"token": {who.session.FormToken}, "customer": {"acme"}, "option": {"yes"}, "text": {""}, "reason": {"x"}, "answer": {"1"},
						"version": {"1"}, "loop": {lease.SizesLoop}, "of": {"test", mark + "/shop", "make " + mark},
						"file": {ruleFile("retry")}, "notes": {"x"}, "machine": {"builder-1"}}
					ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond) // a stream goes on until then
					req := httptest.NewRequestWithContext(ctx, method, "https://dy.example.test"+at+"?"+q, strings.NewReader(form.Encode()))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					cancel()
					if strings.Contains(rec.Body.String(), mark) {
						t.Errorf("%s: %s %s?%s = %d shows the other customer's:\n%s", group, method, at, q, rec.Code, rec.Body)
					}
					if strings.HasPrefix(q, "customer=acme") && rec.Code != http.StatusForbidden && path != "/board" {
						t.Errorf("%s: %s %s?%s = %d, want 403", group, method, at, q, rec.Code)
					}
				}
			}
		}
		if tried < 20 {
			t.Fatalf("only %d routes were tried", tried)
		}
	}
	if after := head(); after != before {
		t.Errorf("the other customer's log went from %d to %d", before.Seq, after.Seq)
	}

	// Their own customer they see, and the first page lists it alone.
	who := person("viewers@example.test", []string{"viewers"}, boardNow)
	h := NewWebHandler(who, roles, b)
	for target, want := range map[string]string{
		"/board": `customer=local`, "/board/blockers?customer=local": "Shall apple ship?", "/board/blockers/" + ownBlocker + "?customer=local": "Shall apple ship?",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://dy.example.test"+target, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "acme") {
			t.Errorf("GET %s = %d, want %q in it and no other customer:\n%s", target, rec.Code, want, rec.Body)
		}
	}
}

// The rules, notes and join codes that a form posts are for the customer in
// the page's address, whatever customer the form names, and for none when
// the address names none.
func TestAFormIsForTheCustomerOfItsPage(t *testing.T) {
	w := newWorld(t)
	heads := func() (local, acme uint64) {
		t.Helper()
		for c, seq := range map[eventlog.CustomerID]*uint64{"local": &local, "acme": &acme} {
			h, err := w.store.Head(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			*seq = h.Seq
		}
		return local, acme
	}
	for _, tc := range []struct {
		path string
		who  fakeSignIn
		form url.Values
		want int
	}{
		{"/board/rules", anOperatorNow, url.Values{"file": {ruleFile("retry")}}, http.StatusSeeOther},
		{"/board/notes", anOperatorNow, url.Values{"notes": {"Ask first."}, "version": {"0"}}, http.StatusSeeOther},
		{"/board/machines/join", anAdminNow, url.Values{"machine": {"builder-1"}}, http.StatusOK},
	} {
		tc.form.Set("customer", "acme")
		before, _ := heads()
		if code := w.post(t, tc.who, tc.path, tc.form); code != http.StatusSeeOther {
			t.Errorf("POST %s with no customer = %d, want 303 to the board", tc.path, code)
		}
		if local, acme := heads(); local != before || acme != 0 {
			t.Errorf("POST %s with no customer: local from %d to %d, acme at %d", tc.path, before, local, acme)
		}
		if code := w.post(t, tc.who, tc.path+"?customer=local", tc.form); code != tc.want {
			t.Errorf("POST %s?customer=local = %d, want %d", tc.path, code, tc.want)
		}
		if local, acme := heads(); local <= before || acme != 0 {
			t.Errorf("POST %s?customer=local: local from %d to %d, acme at %d; want it in local's log", tc.path, before, local, acme)
		}
	}
}

// oneCaller names every caller as one identity.
type oneCaller role.Identity

func (o oneCaller) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	return role.NewContext(ctx, role.Identity(o)), nil
}

// The event stream follows the customers its caller may see and refuses to
// name another.
func TestTheEventStreamKeepsToItsCallersCustomers(t *testing.T) {
	w := newWorld(t)
	roles, err := role.NewMapping([]role.Grant{{Group: "g", Roles: []role.Role{role.Viewer}, Customers: []string{"local"}}})
	if err != nil {
		t.Fatal(err)
	}
	stream := NewEventsHandler(EventsOptions{Log: w.store, Customers: w.board.Customers.(*customer.Service)})
	id := roles.Identity("vic", []string{"g"})
	w.register(t, "local", "apple-bot", "")
	w.register(t, "acme", mark+"-bot", "")
	h := NewWebHandler(fakeSignIn{}, roles, w.board, WithEvents(Caller{Auth: oneCaller(id)}, stream))
	for q, want := range map[string]int{
		"after=local:0": http.StatusOK, "customer=local&after=local:0": http.StatusOK, "after=acme:0": http.StatusBadRequest,
		"customer=acme": http.StatusForbidden, "customer=local&customer=acme": http.StatusForbidden, "customer=": http.StatusForbidden,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond) // a stream goes on until then
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "https://dy.example.test"+EventsPath+"?"+q, nil))
		cancel()
		if rec.Code != want || strings.Contains(rec.Body.String(), "apple-bot") != (want == http.StatusOK) || strings.Contains(rec.Body.String(), mark) {
			t.Errorf("GET %s?%s = %d, want %d, with local's event alone:\n%s", EventsPath, q, rec.Code, want, rec.Body)
		}
	}
	for name, id := range map[string]role.Identity{"as signed in": id, "narrowed": id.For("local")} {
		ctx := role.NewContext(t.Context(), id)
		if got, _, err := stream.customers(ctx, nil); err != nil || !slices.Equal(got, []eventlog.CustomerID{"local"}) {
			t.Errorf("%s: follows %v, %v", name, got, err)
		}
		if got, code, err := stream.customers(ctx, []string{"local", "acme"}); err == nil || code != http.StatusForbidden {
			t.Errorf("%s: named another: %v, %d", name, got, code)
		}
	}
	if got, code, err := stream.customers(role.NewContext(t.Context(), id.For("acme")), nil); err == nil || code != http.StatusForbidden {
		t.Errorf("narrowed to another: %v, %d", got, code)
	}
}
