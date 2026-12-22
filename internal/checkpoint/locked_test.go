package checkpoint

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A locked copy needs all its settings, and a bucket whose objects can be
// locked; anything else stops it before a checkpoint is copied.
func TestNewLockedCopyRefuses(t *testing.T) {
	lockXML := map[string]string{
		"not turned on": `<ObjectLockConfiguration></ObjectLockConfiguration>`,
		"turned on":     `<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`,
	}
	for name, body := range lockXML {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := r.URL.Query()["object-lock"]; !ok || r.URL.Path != "/checkpoints" {
					http.Error(w, "unexpected", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			opts := LockedCopyOptions{Endpoint: srv.URL, Region: "us-east-1", Bucket: "checkpoints", AccessKeyID: "id",
				SecretAccessKey: "secret", Lock: time.Hour, HTTPClient: srv.Client()}
			_, err := NewLockedCopy(t.Context(), opts)
			if locked := name == "turned on"; locked != (err == nil) || (!locked && !errors.Is(err, ErrNotLocked)) {
				t.Errorf("NewLockedCopy: %v", err)
			}
		})
	}
	for name, opts := range map[string]LockedCopyOptions{
		"no bucket":      {Region: "r", AccessKeyID: "id", SecretAccessKey: "s", Lock: time.Hour},
		"no credentials": {Region: "r", Bucket: "b", Lock: time.Hour},
		"no lock":        {Region: "r", Bucket: "b", AccessKeyID: "id", SecretAccessKey: "s"},
	} {
		if _, err := NewLockedCopy(t.Context(), opts); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if got := key("acme", 42); got != "checkpoints/acme/00000000000000000042.ckpt" {
		t.Errorf("key = %q", got)
	}
}
