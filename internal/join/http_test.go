package join

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Requests that are not a join are refused before the service sees them.
func TestHandlerRefusesBadRequests(t *testing.T) {
	s, _ := newService(t)
	h := s.Handler()
	for name, body := range map[string]string{
		"not JSON":       "code=x",
		"an extra field": `{"code":"x","csr":"","admin":true}`,
		"no PEM":         `{"code":"x","csr":"MIIB"}`,
		"a certificate":  `{"code":"x","csr":"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"}`,
		"too big":        `{"code":"` + strings.Repeat("a", maxBody) + `"}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, JoinPath, strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, JoinPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d, want 405", rec.Code)
	}
}
