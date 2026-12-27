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
