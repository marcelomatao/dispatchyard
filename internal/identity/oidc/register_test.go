package oidc

import (
	"net/http"
	"slices"
	"testing"
)

// routeRecorder is a Router that keeps the patterns put on it.
type routeRecorder []string

func (r *routeRecorder) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	*r = append(*r, pattern)
}

// Register puts exactly the three sign-in routes on any Router, so a caller
// can give each a permission.
func TestRegisterNamesItsRoutes(t *testing.T) {
	var got routeRecorder
	(&Auth{}).Register(&got)
	want := []string{"GET " + LoginPath, "GET " + CallbackPath, "POST " + LogoutPath}
	if !slices.Equal(got, want) {
		t.Errorf("Register put %v, want %v", got, want)
	}
}
