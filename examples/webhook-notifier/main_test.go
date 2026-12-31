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

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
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

// An address that redirects is an error, and nothing is posted elsewhere.
func TestWebhookNotifierFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			elsewhere.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer hook.Close()
	n := newNotifier()
	if err := n.configure(t.Context(), plugin.Grants{"url": hook.URL, "key": "a key of this test alone"}); err != nil {
		t.Fatal(err)
	}
	_, err := n.Notify(t.Context(), &notifierv1.NotifyRequest{BlockerId: "blk_1", Customer: "acme", Question: "Ship it?"})
	if status.Code(err) != codes.Unavailable || elsewhere.Load() != 0 {
		t.Errorf("a redirect: %v, with %d posts elsewhere; want Unavailable and none", err, elsewhere.Load())
	}
}
