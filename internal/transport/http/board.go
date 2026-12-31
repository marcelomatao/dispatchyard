package httptransport

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Board is what the board's pages read and change: the domain's services,
// which package server builds, the same the admin API calls. A page whose
// service is nil answers 503, as on a broker that keeps no log.
type Board struct {
	// Customers are the broker's customers. Every page about one customer
	// answers 404 for a customer it does not know.
	Customers Customers
	// Blockers reads blockers and records people's answers.
	Blockers Blockers
	// Sessions are the agents' sessions.
	Sessions Sessions
	// Resources are the machines and model accounts and their room.
	Resources Resources
	// Leases are the leases, their queue, and the owners' answers.
	Leases Leases
	// Joins makes the codes machines join with; nil when the broker
	// serves no machines.
	Joins Joins
	// Rules are the customers' rules, and Notes what people write for the
	// judgment agent.
	Rules Rules
	Notes Notes
	// Learned are the values the broker learned from the customers' logs,
	// and LearnedUsed says whether the broker uses what a loop learned of a
	// thing. Nil means it uses none.
	Learned     Learned
	LearnedUsed func(loop string, of []string) bool
	// Events is the event log, which the timeline reads.
	Events Events
	// FreshSignIn is how recent a person's sign-in must be to answer a
	// blocker of level C or D; zero means answer.DefaultFreshSignIn.
	FreshSignIn time.Duration
	// Clock is the time the pages decide at. Nil means time.Now.
	Clock func() time.Time
	// Logger receives what goes wrong that a person is not shown. Nil
	// discards it.
	Logger *slog.Logger
}

// Customers is what the pages use of *customer.Service.
type Customers interface {
	Exists(ctx context.Context, id eventlog.CustomerID) (bool, error)
	List(ctx context.Context) ([]customer.Customer, error)
}

// Blockers is what the pages use of *answer.Service.
type Blockers interface {
	Blockers(ctx context.Context, c eventlog.CustomerID) ([]blocker.Status, error)
	Blocker(ctx context.Context, c eventlog.CustomerID, id string) (blocker.Blocker, blocker.Status, error)
	Recorded(ctx context.Context, c eventlog.CustomerID, id string) (answer.Recorded, error)
	Answer(ctx context.Context, g answer.Given) (answer.Answer, error)
	Reverse(ctx context.Context, g answer.Given, seq uint64) (answer.Answer, error)
}

// Sessions is what the pages use of *agentsession.Service.
type Sessions interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*agentsession.View)) error
}

// Resources is what the pages use of *resource.Service.
type Resources interface {
	Read(ctx context.Context, c eventlog.CustomerID, fn func(*resource.View)) error
}

// Events is what the timeline reads of an eventlog.Store.
type Events interface {
	Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error)
	Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error)
}

var (
	_ Customers = (*customer.Service)(nil)
	_ Blockers  = (*answer.Service)(nil)
	_ Sessions  = (*agentsession.Service)(nil)
	_ Resources = (*resource.Service)(nil)
	_ Events    = eventlog.Store(nil)
)

// The board's templates and static files, built into the binary.
var (
	//go:embed web/templates
	templateFiles embed.FS
	//go:embed web/static
	staticFiles embed.FS
)

// pages are the board's pages by name, each the layout with the page's
// own content.
var pages = parsePages("home", "error", "blockers", "blocker", "answer", "agents", "leases", "machines", "events", "measures", "join", "rules", "notes", "learned")

// decision is a form with nothing to fill in but its button: what it decides
// about one version of something. With no Action there is none.
type decision struct {
	Action, Token string
	Version       int
	Name          string
}

func newDecision(action, token string, version int, name string) decision {
	return decision{Action: action, Token: token, Version: version, Name: name}
}

func parsePages(names ...string) map[string]*template.Template {
	layout := template.Must(template.New("layout.html").Funcs(template.FuncMap{"decision": newDecision}).
		ParseFS(templateFiles, "web/templates/layout.html"))
	out := make(map[string]*template.Template, len(names))
	for _, name := range names {
		out[name] = template.Must(template.Must(layout.Clone()).ParseFS(templateFiles, "web/templates/"+name+".html"))
	}
	return out
}

// view is what every page renders: its title, who is signed in and their
// session's form token, which the page's sign-out form posts, the customer
// it is about, if one, the page's own data, and the live route that keeps
// it up to date, if any.
type view struct {
	Title     string
	Who       string
	FormToken string
	Customer  eventlog.CustomerID
	Page      any
	Live      string
}

// board serves the board's pages from Board's services.
type board struct {
	Board
	log    *slog.Logger
	stream *EventStream // runs the live route, or nil
}

func newBoard(b Board) *board {
	out := &board{Board: b, log: b.Logger}
	if out.log == nil {
		out.log = slog.New(slog.DiscardHandler)
	}
	return out
}

// now is the time the pages decide at.
func (b *board) now() time.Time {
	if b.Clock != nil {
		return b.Clock()
	}
	return time.Now()
}

// maxHomeCustomers is how many customers the first page lists; whoever has
// more names one.
const maxHomeCustomers = 100

// home lets a person open the board of a customer they may read.
func (b *board) home(w http.ResponseWriter, r *http.Request) {
	id, _ := role.FromContext(r.Context())
	var theirs []customer.Customer
	if b.Customers != nil {
		all, err := b.Customers.List(r.Context())
		if err != nil {
			b.internal(w, r, "customers not read", err)
			return
		}
		theirs = slices.DeleteFunc(all, func(c customer.Customer) bool { return !role.Allows(id.For(string(c.ID)), role.Read) })
	}
	b.render(w, r, http.StatusOK, "home", view{Title: "Board", Page: homePage{Customers: theirs[:min(len(theirs), maxHomeCustomers)],
		More: len(theirs) > maxHomeCustomers}})
}

// homePage is what the first page shows.
type homePage struct {
	Customers []customer.Customer
	More      bool // there are more than it lists
}

// customerOf returns the customer the request's "customer" parameter
// names, once the broker knows it and the caller's roles were checked for it.
// Otherwise it answers the request itself and returns false: with the board's
// first page when none is named.
func (b *board) customerOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	id := r.URL.Query().Get("customer")
	switch {
	case id == "":
		http.Redirect(w, r, "/board", http.StatusSeeOther)
		return "", false
	case b.Customers == nil:
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no event log.")
		return "", false
	case len(id) > eventlog.MaxFieldSize:
		b.fail(w, r, http.StatusNotFound, "No such customer.")
		return "", false
	}
	if caller, _ := role.FromContext(r.Context()); caller.Within() != id {
		// The roles were not checked for this customer, such as when the
		// request names two.
		b.fail(w, r, http.StatusForbidden, "Name one customer.")
		return "", false
	}
	c := eventlog.CustomerID(id)
	ok, err := b.Customers.Exists(r.Context(), c)
	switch {
	case err != nil:
		b.internal(w, r, "customer not read", err)
		return "", false
	case !ok:
		b.fail(w, r, http.StatusNotFound, "No such customer.")
		return "", false
	}
	return c, true
}

// render renders the page name with v, the signed-in person and their
// form token, and sends it with status. A page that does not render is
// logged and answered 500, with nothing of it sent.
func (b *board) render(w http.ResponseWriter, r *http.Request, status int, name string, v view) {
	if id, ok := role.FromContext(r.Context()); ok {
		v.Who = id.Name
	}
	if s, ok := oidc.SessionFrom(r.Context()); ok {
		v.FormToken = s.FormToken
	}
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, "layout", v); err != nil {
		b.log.ErrorContext(r.Context(), "board page not rendered", "page", name, "err", err)
		pageHeaders(w)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal error\n"))
		return
	}
	pageHeaders(w)
	w.WriteHeader(status)
	// The status is sent; a failed write cannot be reported to anyone.
	_, _ = buf.WriteTo(w)
}

// renderSection renders section, a template of the page name, with data:
// the part of the page the live route sends again as it changes.
func renderSection(name, section string, data any) (string, error) {
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, section, data); err != nil {
		return "", fmt.Errorf("render %s of %s: %w", section, name, err)
	}
	return buf.String(), nil
}

// fail answers with status and msg on the board's error page.
func (b *board) fail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	b.render(w, r, status, "error", view{Title: http.StatusText(status), Page: msg})
}

// internal logs err, which may describe the server, and answers 500
// without it.
func (b *board) internal(w http.ResponseWriter, r *http.Request, what string, err error) {
	b.log.ErrorContext(r.Context(), what, "err", err)
	b.fail(w, r, http.StatusInternalServerError, "Something went wrong on the broker; it is logged.")
}

// staticHandler serves the board's style sheet and script, and no
// directory listing. A file it does not have is answered 404 before the
// file server sees it, which would drop the response's Cache-Control.
func staticHandler() http.Handler {
	sub, err := fs.Sub(staticFiles, "web")
	if err != nil {
		panic(err) // the embedded tree always has web/
	}
	files := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if fi, err := fs.Stat(sub, name); strings.HasSuffix(r.URL.Path, "/") || err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}
