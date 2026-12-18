package httptransport

import (
	"html/template"
	"net/http"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// SignIn is what the web pages need from people's sign-in, as *oidc.Auth
// gives it.
type SignIn interface {
	// Register puts the sign-in routes on mux.
	Register(mux *http.ServeMux)
	// RequireSignIn guards next with the person's session.
	RequireSignIn(next http.Handler) http.Handler
}

var _ SignIn = (*oidc.Auth)(nil)

// NewWebHandler returns the pages people use in cluster mode: the sign-in
// routes and the board, which needs a signed-in person. Requests that change
// something are refused when a browser sends them from another site.
func NewWebHandler(s SignIn) http.Handler {
	mux := http.NewServeMux()
	s.Register(mux)
	mux.Handle("GET /board", s.RequireSignIn(http.HandlerFunc(boardPlaceholder)))
	mux.Handle("GET /{$}", http.RedirectHandler("/board", http.StatusSeeOther))
	return http.NewCrossOriginProtection().Handler(mux)
}

// boardPage is the placeholder board: who is signed in, and a way out. The
// board's own pages replace it.
var boardPage = template.Must(template.New("board").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatchyard</title></head>
<body><p>signed in as {{.}}</p>
<form method="post" action="/auth/logout"><button type="submit">Sign out</button></form>
</body></html>
`))

// boardPlaceholder shows the signed-in person's verified email, or else
// their subject, escaped.
func boardPlaceholder(w http.ResponseWriter, r *http.Request) {
	s, ok := oidc.SessionFrom(r.Context())
	if !ok {
		http.Error(w, "not signed in", http.StatusUnauthorized)
		return
	}
	name := s.Subject
	if s.EmailVerified && s.Email != "" {
		name = s.Email
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
	// The status is sent with the first write; a failed write cannot be
	// reported to anyone.
	_ = boardPage.Execute(w, name)
}
