package oidc

import (
	"html/template"
	"net/http"
)

// The messages a person may see. They are fixed text: nothing the provider
// or the request sent is ever shown.
const (
	msgBadRequest = "This sign-in link is not valid."
	msgBusy       = "Too many sign-ins are under way. Try again in a few minutes."
	msgBroken     = "Sign-in is not working right now. Try again later."
)

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatchyard</title></head>
<body><p>{{.Message}}</p>{{if .Retry}}<p><a href="{{.Retry}}">Sign in</a></p>{{end}}</body></html>
`))

// page answers with status and a short page holding msg and a link to sign
// in again.
func page(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The status is sent; a failed write cannot be reported to anyone.
	_ = pageTemplate.Execute(w, struct{ Message, Retry string }{msg, LoginPath})
}
