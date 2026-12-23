package httptransport

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

var anAdminNow = person("root@example.test", []string{"dy-admins"}, boardNow)

// An admin makes a join code for a machine; the page shows it once, with
// the command to run and when it stops working, and the code joins that
// machine. Others cannot open the form or post it.
func TestJoinPage(t *testing.T) {
	w := newWorld(t)
	target := "/board/machines/join?customer=local"
	form := w.okPage(t, anAdminNow, target)
	if form.byID("machine") == nil {
		t.Fatalf("the form has no machine field:\n%s", form.text())
	}
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	post := url.Values{"token": {anAdminNow.session.FormToken}, "machine": {"builder-1"}}
	rec := w.serve(t, anAdminNow, http.MethodPost, target, post, same)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d:\n%s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the code's page is cached: %q", got)
	}
	p := parsePage(t, rec.Body.String())
	cmd := p.byID("join-command")
	if cmd == nil || p.byID("join-expires") == nil {
		t.Fatalf("no command or expiry:\n%s", p.text())
	}
	fields := strings.Fields(textOf(cmd))
	i := slices.Index(fields, "--code")
	if i < 0 || i+1 >= len(fields) {
		t.Fatalf("the command has no code: %v", fields)
	}
	code := fields[i+1]
	if !strings.HasPrefix(code, "dyj1.local.") {
		t.Fatalf("the code %q is not the customer's", code)
	}
	if !strings.Contains(textOf(p.byID("join-expires")), "2026-12-18 09:10 UTC") {
		t.Errorf("the expiry: %s", textOf(p.byID("join-expires")))
	}
	sum := sha256.Sum256([]byte(code))
	if strings.Contains(rec.Body.String(), hex.EncodeToString(sum[:])) {
		t.Error("the page shows the code's hash")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	if _, id, err := w.joins.Join(t.Context(), code, csr); err != nil || !strings.HasSuffix(id.String(), "/customer/local/machine/builder-1") {
		t.Errorf("the code joins %s, %v; want builder-1", id, err)
	}

	bad := url.Values{"token": {anAdminNow.session.FormToken}, "machine": {"Has Space"}}
	if rec := w.serve(t, anAdminNow, http.MethodPost, target, bad, same); rec.Code != http.StatusBadRequest ||
		parsePage(t, rec.Body.String()).byID("form-error") == nil {
		t.Errorf("a bad name: %d", rec.Code)
	}
	noToken := url.Values{"machine": {"builder-2"}}
	if rec := w.serve(t, anAdminNow, http.MethodPost, target, noToken, same); rec.Code != http.StatusForbidden {
		t.Errorf("no token: %d, want 403", rec.Code)
	}
	for _, who := range []fakeSignIn{aViewerNow, anOperatorNow} {
		if rec := w.get(t, who, target); rec.Code != http.StatusForbidden {
			t.Errorf("GET as %s: %d, want 403", who.session.Email, rec.Code)
		}
		post := url.Values{"token": {who.session.FormToken}, "machine": {"builder-3"}}
		if rec := w.serve(t, who, http.MethodPost, target, post, same); rec.Code != http.StatusForbidden {
			t.Errorf("POST as %s: %d, want 403", who.session.Email, rec.Code)
		}
	}
	w.board.Joins = nil
	if rec := w.get(t, anAdminNow, target); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no machines: %d, want 503", rec.Code)
	}
}
