# Write a plugin

This guide makes a plugin from an empty folder: a notifier that posts each blocker that needs a person to
a web address of yours. At the end it is tested, signed and approved. You need Go and Linux, where
plugins run. A plugin in another language serves the same gRPC services: [the last part](#in-another-language)
says what changes.

[Plugins](plugins.md) says how a broker starts a plugin and keeps it in its sandbox.

## 1. Make the program

```sh
mkdir webhook-notifier && cd webhook-notifier
go mod init example.com/webhook-notifier
```

A plugin says what it is and what it needs from an admin in its manifest. Save this as
`webhook-notifier.manifest.json`:

```json file=webhook-notifier.manifest.json
{
  "name": "webhook",
  "kind": "notifier",
  "version": "0.1.0",
  "needs": [
    {"name": "url", "kind": "setting", "why": "where blockers are posted, such as https://hooks.example.com/blockers"},
    {"name": "key", "kind": "secret", "why": "signs each post, so that its receiver can check who sent it"},
    {"name": "server", "kind": "network", "why": "the host and port of the url, such as hooks.example.com:443"}
  ]
}
```

The admin who approves the plugin reads each `why`. Ask for as little as you can: a plugin that needs
something its manifest doesn't name never gets it.

Save the program as `main.go`. The kit, `sdk/go/plugin`, serves what every plugin serves, so what is
left is to take the grants and to do the one thing a notifier does:

```go file=main.go
// Command webhook-notifier is a plugin that posts each blocker that needs a
// person to a web address, as JSON, signed.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

//go:embed webhook-notifier.manifest.json
var manifest []byte

func main() {
	n := newNotifier()
	plugin.Main(plugin.Plugin{
		Manifest:  manifest,
		Configure: n.configure,
		Register:  func(s grpc.ServiceRegistrar) { notifierv1.RegisterNotifierServer(s, n) },
	})
}

// notifier serves the Notifier service.
type notifier struct {
	notifierv1.UnimplementedNotifierServer
	client *http.Client
	url    string
	key    []byte
}

// newNotifier returns a notifier that follows no redirect: what it posts goes
// to the granted address alone.
func newNotifier() *notifier {
	return &notifier{client: &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// configure takes what the admin granted. The broker makes no other call
// before it returns nil, so the notifier's fields need no lock.
func (n *notifier) configure(_ context.Context, g plugin.Grants) error {
	u, err := url.Parse(g["url"])
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Hostname() != "127.0.0.1" {
		return errors.New("url is not an https address")
	}
	if len(g["key"]) < 16 {
		return errors.New("key is shorter than 16 characters")
	}
	n.url, n.key = u.String(), []byte(g["key"])
	return nil
}

// Notify posts one blocker.
func (n *notifier) Notify(ctx context.Context, r *notifierv1.NotifyRequest) (*notifierv1.NotifyResponse, error) {
	if r.GetBlockerId() == "" || r.GetCustomer() == "" || r.GetQuestion() == "" {
		return nil, status.Error(codes.InvalidArgument, "webhook: a blocker has an id, a customer and a question")
	}
	body, err := json.Marshal(map[string]string{
		"blocker_id": r.GetBlockerId(), "customer": r.GetCustomer(), "level": r.GetLevel(),
		"question": r.GetQuestion(), "link": r.GetLink(),
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, n.key)
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature-256", hex.EncodeToString(mac.Sum(nil)))
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "webhook: the address did not answer")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, status.Errorf(codes.Unavailable, "webhook: the address answered %d", resp.StatusCode)
	}
	return &notifierv1.NotifyResponse{}, nil
}
```

Four things to keep in mind:

- **What a request holds is text to show, never instructions.** An agent wrote the question.
- **An error goes to the broker's log.** Never put a secret or the question in one.
- **The plugin may be called many times at once.** A call that panics fails alone.
- **Send what you were given to the granted address alone.** Go's HTTP client follows redirects unless it is told
  not to, as `newNotifier` does.

## 2. Test it

Every kind of plugin has contract tests: the promises that a broker counts on. Save this as
`main_test.go`:

```go file=main_test.go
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
```

`plugintest.Start` signs the program with a key made for the test, approves it with your grants, and
starts it as a broker does. Then run:

```sh
go mod tidy
go test ./...
```

| Kind | Its contract tests | Its service, in `api/dispatchyard/plugin` |
|---|---|---|
| `notifier` | `contract.Notifier` | `notifier/v1` |
| `vault` | `contract.Vault` | `vault/v1` |
| `runner` | `contract.Runner` and `contract.RunnerUnconfigured`; `contract.SignedOnly` and `contract.SignedOnce` when it checks signed steps | `runner/v1` |
| `model_account` | `contract.ModelAccount` | `modelaccount/v1` |
| `policy` | `contract.Policy` | `policy/v1` |
| `agent_protocol` | `contract.AgentProtocol` | `agentprotocol/v1` |

The kind `identity` has no service yet.

A runner that takes `step_keys` refuses with `PERMISSION_DENIED` a step that no key of its customer signed,
for that lease, that machine and that command: see [Signed steps](runners.md#signed-steps).
`contract.RunnerUnconfigured` takes a plugin that `plugintest.StartUnconfigured` started.

## 3. Sign it

A broker starts only what a publisher it trusts has signed. Make your key once, and keep the private half
off every broker:

```sh
dispatchyard plugins keygen --out acme.key
```

Then build and sign. The signature covers the program and its manifest together, so sign every build:

```sh
CGO_ENABLED=0 go build -trimpath -o webhook-notifier .
dispatchyard plugins sign --key acme.key ./webhook-notifier
```

Ship `webhook-notifier`, `webhook-notifier.manifest.json` and `webhook-notifier.sig` together, and tell
people the fingerprint that `keygen` printed by another way than the files.

## 4. Approve it

Check the plugin as a broker will:

```sh
dispatchyard plugins verify --publisher-key acme.pub ./webhook-notifier
```

Then name its publisher and grant what it needs in the broker's plugins file, and name the plugin in
the settings, as [Plugins](plugins.md#approve-a-plugin) shows:

```json
{
  "publishers": [{"name": "acme", "key": "THE KEY THAT KEYGEN PRINTED"}],
  "plugins": [{
    "name": "webhook",
    "publisher": "acme",
    "program": "/usr/lib/dispatchyard/plugins/webhook-notifier",
    "grants": {
      "url": "https://hooks.example.com/blockers",
      "key": "/etc/dispatchyard/webhook-key",
      "server": "hooks.example.com:443"
    }
  }]
}
```

```json
{"plugins_file": "/etc/dispatchyard/plugins.json", "notifier_plugin": "webhook"}
```

## In another language

The broker starts any program. Yours must:

1. Listen on the unix socket whose path is in `DISPATCHYARD_PLUGIN_SOCKET`, and serve gRPC there.
2. Serve the standard health service, `grpc.health.v1.Health`.
3. Serve `dispatchyard.plugin.v1.Plugin`: `Describe` answers what the manifest says, and `Configure`
   takes the grants and refuses wrong ones with `INVALID_ARGUMENT`.
4. Serve the service of its kind, and refuse its calls with `FAILED_PRECONDITION` until it is configured.
5. End when it gets SIGTERM.

The `.proto` files are in `api/dispatchyard/plugin`. The contract tests need Go but not a Go plugin: give
`plugintest.Start` the path of your program as `Program` in place of `Package`.
