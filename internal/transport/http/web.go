package httptransport

import (
	"html/template"
	"net/http"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// SignIn is what the web pages need from people's sign-in, as *oidc.Auth
// gives it.
type SignIn interface {
	// Register puts the sign-in routes on mux.
	Register(mux oidc.Router)
	// RequireSignIn guards next with the person's session.
	RequireSignIn(next http.Handler) http.Handler
}

var _ SignIn = (*oidc.Auth)(nil)

// webPermissions is the permission each route of the pages needs, the
// sign-in routes' included. Every route NewWebHandler registers has an entry
// (TestEveryWebRouteHasAPermission); one without is refused to everyone.
func webPermissions() map[string]role.Permission {
	return map[string]role.Permission{
		"GET " + oidc.LoginPath:    role.Public,
		"GET " + oidc.CallbackPath: role.Public,
		"POST " + oidc.LogoutPath:  role.Public,
		"GET /{$}":                 role.Public, // a redirect to the board
		"GET /static/":             role.Public, // the board's style sheet and script
		"GET /board":               role.Read,
		"GET /board/blockers":      role.Read,
		"GET /board/blockers/{id}": role.Read,
		// Answering: the blocker's level is checked against the person's
		// roles and sign-in by answer.ForPerson.
		"GET /board/blockers/{id}/answer":   role.Answer,
		"POST /board/blockers/{id}/answer":  role.Answer,
		"GET /board/blockers/{id}/reverse":  role.Answer,
		"POST /board/blockers/{id}/reverse": role.Answer,
		"GET /board/agents":                 role.Read,
		"GET /board/leases":                 role.Read,
		// An owner's answer about a silent agent's lease: operators. No
		// fresh sign-in is asked, unlike a blocker of level C or D: keeping
		// or releasing a lease commits the owner to nothing but its room.
		"POST /board/leases/{id}/keep":    role.Answer,
		"POST /board/leases/{id}/release": role.Answer,
		"GET /board/machines":             role.Read,
		// Making a join code adds a machine: admins.
		"GET /board/machines/join":  role.Manage,
		"POST /board/machines/join": role.Manage,
		"GET /board/measures":       role.Read, // from the log's clear fields
		"GET /board/rules":          role.Read,
		// Rules: confirming one, or rolling one back, puts answers in a
		// person's place, so operators, and the service checks their level.
		// Admins too may propose, reject and remove one, which makes none
		// answer; the service refuses anyone else.
		"POST /board/rules":               role.Read,
		"POST /board/rules/{id}/confirm":  role.Answer,
		"POST /board/rules/{id}/rollback": role.Answer,
		"POST /board/rules/{id}/reject":   role.Read,
		"POST /board/rules/{id}/remove":   role.Read,
		// The notes steer the judgment agent's answers: operators, and the
		// service checks their level.
		"GET /board/notes":  role.Read,
		"POST /board/notes": role.Answer,
		// What the broker learned: an admin puts a version back.
		"GET /board/learned":           role.Read,
		"POST /board/learned/rollback": role.Manage,
		// The timeline shows events' clear fields, never their data.
		"GET /board/events": role.Read,
		// The live route sends again the sections of the pages above.
		"GET " + livePath:   role.Read,
		"GET " + EventsPath: role.Events, // an API route: a bearer token, not the cookie
	}
}

// WebOption configures NewWebHandler.
type WebOption func(*guardedMux)

// WithEvents serves the event stream, events, at EventsPath beside the
// pages, to the callers c names by their bearer tokens, as the admin API
// names them. A nil events answers 503 to the callers let through.
// Without this option the route refuses everyone with 401.
func WithEvents(c Caller, events http.Handler) WebOption {
	return func(g *guardedMux) { g.api, g.events = c, events }
}

// WithLive keeps the board's pages up to date as the log moves: they
// follow it through the live route, which runs on s, so its streams count
// toward s's bound on each person's open streams and end when s closes.
// Without this option the pages do not follow the log and the route
// answers 503.
func WithLive(s *EventStream) WebOption {
	return func(g *guardedMux) { g.live = s }
}

// NewWebHandler returns the pages people use in cluster mode: the sign-in
// routes, the board, which reads and changes b's services, and the event
// stream (see WithEvents). Each route needs the permission webPermissions
// gives it: a page but a public one needs a signed-in person whose groups
// give, through roles, a role that allows it, and the stream a caller named
// by their bearer token with such a role. Requests that change something
// are refused when a browser sends them from another site. Every response
// carries the security headers, its errors and redirects included.
func NewWebHandler(s SignIn, roles role.Mapping, b Board, opts ...WebOption) http.Handler {
	h, _ := newWebMux(s, roles, b, opts...)
	return withSecurityHeaders(http.NewCrossOriginProtection().Handler(h))
}

// withSecurityHeaders sets on every response, before next writes it, the
// headers pageHeaders sets on a page but its type: the pages' policy, no
// sniffing, no referrer and no caching. A handler may set its own
// Cache-Control, as the static files do.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w.Header())
		next.ServeHTTP(w, r)
	})
}

// newWebMux returns the pages' routes and the patterns registered, for the
// test that each has a permission.
func newWebMux(s SignIn, roles role.Mapping, b Board, opts ...WebOption) (http.Handler, []string) {
	r := &guardedMux{
		mux: http.NewServeMux(), perms: webPermissions(), signIn: s, roles: roles,
	}
	for _, o := range opts {
		o(r)
	}
	s.Register(r)
	bd := newBoard(b)
	bd.stream = r.live
	r.Handle("GET /static/", staticHandler())
	r.HandleFunc("GET /board", bd.home)
	r.HandleFunc("GET /board/blockers", bd.blockers)
	r.HandleFunc("GET /board/blockers/{id}", bd.blocker)
	r.HandleFunc("GET /board/blockers/{id}/answer", bd.answerForm)
	r.HandleFunc("POST /board/blockers/{id}/answer", bd.answer)
	r.HandleFunc("GET /board/blockers/{id}/reverse", bd.reverseForm)
	r.HandleFunc("POST /board/blockers/{id}/reverse", bd.reverse)
	r.HandleFunc("GET /board/agents", bd.agents)
	r.HandleFunc("GET /board/leases", bd.leases)
	r.HandleFunc("POST /board/leases/{id}/keep", bd.keepLease)
	r.HandleFunc("POST /board/leases/{id}/release", bd.releaseLease)
	r.HandleFunc("GET /board/machines", bd.machines)
	r.HandleFunc("GET /board/machines/join", bd.joinForm)
	r.HandleFunc("POST /board/machines/join", bd.makeJoinCode)
	r.HandleFunc("GET /board/events", bd.events)
	r.HandleFunc("GET "+livePath, bd.live)
	r.HandleFunc("GET /board/measures", bd.measuresOf)
	r.HandleFunc("GET /board/rules", bd.showRules)
	r.HandleFunc("POST /board/rules", bd.addRules)
	r.HandleFunc("POST /board/rules/{id}/confirm", bd.confirmRule)
	r.HandleFunc("POST /board/rules/{id}/rollback", bd.rollbackRule)
	r.HandleFunc("POST /board/rules/{id}/reject", bd.rejectRule)
	r.HandleFunc("POST /board/rules/{id}/remove", bd.removeRule)
	r.HandleFunc("GET /board/notes", bd.showNotes)
	r.HandleFunc("POST /board/notes", bd.writeNotes)
	r.HandleFunc("GET /board/learned", bd.showLearned)
	r.HandleFunc("POST /board/learned/rollback", bd.rollBackLearned)
	r.Handle("GET /{$}", http.RedirectHandler("/board", http.StatusSeeOther))
	r.registerAPI()
	return r.mux, r.patterns
}

// NewAPIHandler returns the API routes alone, the event stream, for a
// listener without the pages: the local socket. Each route needs the
// permission webPermissions gives it, of a caller c names; events nil
// answers 503 to the callers let through.
func NewAPIHandler(c Caller, events http.Handler) http.Handler {
	r := &guardedMux{mux: http.NewServeMux(), perms: webPermissions(), api: c, events: events}
	r.registerAPI()
	return r.mux
}

// registerAPI registers the API routes.
func (g *guardedMux) registerAPI() {
	events := g.events
	if events == nil {
		events = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainError(w, "not available: this broker serves no event stream", http.StatusServiceUnavailable)
		})
	}
	g.handleAPI("GET "+EventsPath, events)
}

// guardedMux registers each route behind the check its permission needs.
type guardedMux struct {
	mux      *http.ServeMux
	perms    map[string]role.Permission
	signIn   SignIn
	roles    role.Mapping
	api      Caller       // names the callers of API routes
	events   http.Handler // the event stream, or nil
	live     *EventStream // what the board's live route runs on, or nil
	patterns []string
}

var _ oidc.Router = (*guardedMux)(nil)

// Handle registers h for pattern: as it is for a public route, behind
// sign-in and the role check for any other, and in place of h a refusal for
// a pattern with no permission.
func (g *guardedMux) Handle(pattern string, h http.Handler) {
	g.register(pattern, h, func(p role.Permission, h http.Handler) http.Handler {
		return g.signIn.RequireSignIn(requireRole(g.roles, p, h))
	})
}

// handleAPI registers h for pattern as an API route, as Handle does but
// with the API's callers in place of people's sign-in.
func (g *guardedMux) handleAPI(pattern string, h http.Handler) {
	g.register(pattern, h, func(p role.Permission, h http.Handler) http.Handler {
		return g.api.Require(pattern, p, h)
	})
}

// register registers h for pattern: as it is for a public route, behind
// guard for any other, and in place of h a refusal for a pattern with no
// permission.
func (g *guardedMux) register(pattern string, h http.Handler, guard func(role.Permission, http.Handler) http.Handler) {
	g.patterns = append(g.patterns, pattern)
	p, ok := g.perms[pattern]
	switch {
	case !ok:
		h = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		})
	case p != role.Public:
		h = guard(p, h)
	}
	g.mux.Handle(pattern, h)
}

// HandleFunc registers f for pattern, as Handle does.
func (g *guardedMux) HandleFunc(pattern string, f func(http.ResponseWriter, *http.Request)) {
	g.Handle(pattern, http.HandlerFunc(f))
}

// requireRole calls next, with the person's role.Identity in the request's
// context, when the groups of the session RequireSignIn found give a role
// that allows p, and otherwise answers 403. The identity carries the
// session's sign-in: OpenID Connect, by its issuer and subject, at its
// auth_time and until the session ends. A request that names a customer is allowed by the roles held for
// that customer, and next gets the identity narrowed to it. One that names
// none is allowed to whoever may for some customer, with the identity as it
// signed in, which holds only what counts for every customer.
func requireRole(roles role.Mapping, p role.Permission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := oidc.SessionFrom(r.Context())
		if !ok {
			http.Error(w, "not signed in", http.StatusUnauthorized)
			return
		}
		id := roles.Identity(displayName(s), s.Groups).WithSignIn(role.SignIn{
			Method: role.SignInOIDC, Issuer: s.Issuer, Subject: s.Subject, At: s.AuthTime, Expires: s.ExpiresAt,
		})
		id, allowed := narrowed(r, id, p)
		if !allowed {
			pageHeaders(w)
			w.WriteHeader(http.StatusForbidden)
			// The status is sent; a failed write cannot be reported.
			_ = noRolePage.Execute(w, struct{ Who, FormToken string }{id.Name, s.FormToken})
			return
		}
		next.ServeHTTP(w, r.WithContext(role.NewContext(r.Context(), id)))
	})
}

// narrowed is id narrowed to the customer that r names, if it names one, and
// whether it allows what p covers there, or, with none named, for some
// customer.
func narrowed(r *http.Request, id role.Identity, p role.Permission) (role.Identity, bool) {
	q := r.URL.Query()["customer"]
	if len(q) == 1 && q[0] != "" {
		id = id.For(q[0])
		return id, role.Allows(id, p)
	}
	return id, role.AllowsSome(id, p)
}

// displayName is the person's verified email, or else their subject.
func displayName(s oidc.Session) string {
	if s.EmailVerified && s.Email != "" {
		return s.Email
	}
	return s.Subject
}

// pagePolicy is the content security policy of every page: the broker's
// own script and style sheet and nothing else, no inline script or style,
// connections (the live route's stream) only to the broker, forms posted
// only to the broker, no base element and no framing. It requires Trusted
// Types, with one policy, the board's: a script can put a string into a
// sink that parses HTML or loads code only through it, and board.js passes
// it only the sections the broker rendered.
const pagePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"frame-ancestors 'none'; form-action 'self'; base-uri 'none'; " +
	"require-trusted-types-for 'script'; trusted-types board"

// pageHeaders sets the headers of every page: HTML, never cached, sent to
// no other site as a referrer, and under pagePolicy.
func pageHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	securityHeaders(w.Header())
}

// securityHeaders sets in h what every response of the web handler
// carries: not cached, not sniffed, sent to no other site as a referrer,
// and under pagePolicy.
func securityHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", pagePolicy)
}

// noRolePage tells a signed-in person their groups give no role that opens
// the page, and lets them sign out, with their session's form token, to
// try another account.
var noRolePage = template.Must(template.New("no-role").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatchyard</title></head>
<body><p>signed in as {{.Who}}, with no role that opens this page.
Ask an admin to add you to a group that gives one.</p>
<form method="post" action="/auth/logout"><input type="hidden" name="token" value="{{.FormToken}}">
<button type="submit">Sign out</button></form>
</body></html>
`))
