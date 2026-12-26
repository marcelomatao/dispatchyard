package node

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The steps' pods are read with the service account's token, by the runner's
// label, in the steps' namespace, page after page.
func TestKubeStepPods(t *testing.T) {
	answer := func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/steps/pods" || r.Header.Get("Authorization") != "Bearer sa-token" ||
			q.Get("labelSelector") != "app.kubernetes.io/managed-by=dispatchyard" || !strings.Contains(r.Header.Get("Accept"), "PartialObjectMetadataList") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if q.Get("continue") == "" {
			_, _ = w.Write([]byte(`{"metadata":{"continue":"more/2="},"items":[{"metadata":{"uid":"a"}},{"metadata":{"uid":"b"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{},"items":[{"metadata":{"uid":"c-` + q.Get("continue") + `"}}]}`))
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(answer))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k := &KubeStepPods{API: u, Namespace: "steps", ServiceAccount: dir}
	if _, err := k.UIDs(t.Context()); err == nil {
		t.Error("with no service account, it read pods")
	}
	write("token", "sa-token\n")
	write("ca.crt", "not a certificate")
	if _, err := k.UIDs(t.Context()); err == nil {
		t.Error("with no certificate, it read pods")
	}
	write("ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	got, err := k.UIDs(t.Context())
	if err != nil || len(got) != 3 || !got["a"] || !got["b"] || !got["c-more/2="] {
		t.Errorf("UIDs = %v, %v", got, err)
	}
	write("token", "another")
	if _, err := k.UIDs(t.Context()); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a refused read: %v, want the API server's answer", err)
	}
}
