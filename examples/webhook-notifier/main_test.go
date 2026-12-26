//go:build linux

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/plugintest"
)

// The plugin, started as the broker starts it, keeps every promise of a
// notifier, and signs what it posts.
func TestWebhookNotifier(t *testing.T) {
	const key = "a key of this test alone"
	var posts atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(body)
		if r.Header.Get("X-Signature-256") != hex.EncodeToString(mac.Sum(nil)) || !strings.Contains(string(body), "Ship it?") {
			t.Errorf("posted %s, signed %s", body, r.Header.Get("X-Signature-256"))
		}
		posts.Add(1)
	}))
	defer hook.Close()

	conn := plugintest.Start(t, plugintest.Plugin{Package: ".", Manifest: manifest, Grants: map[string]string{
		"url": hook.URL, "key": key, "server": strings.TrimPrefix(hook.URL, "http://"),
	}})
	contract.Plugin(t, conn, manifest)
	contract.Notifier(t, conn)
	if n := posts.Load(); n != 1 {
		t.Errorf("%d posts, want one: what the contract refuses is not posted", n)
	}
}
