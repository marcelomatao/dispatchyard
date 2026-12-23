// Package openbao is the vault plugin for OpenBao: it issues each model
// call's lease a key for one model account from an OpenBao secrets engine
// that makes keys on demand, wrapped so that only the step can read it,
// revokes it when the lease ends, and reads the broker's own secrets from
// a key/value store.
package openbao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxAnswer bounds what the plugin reads of one answer from OpenBao.
const maxAnswer = 1 << 20

// ErrRefused is OpenBao refusing a request, or answering what it should not.
var ErrRefused = errors.New("openbao: refused")

// client calls OpenBao's HTTP API with one token.
type client struct {
	base  *url.URL
	token string
	http  *http.Client
}

// newClient checks address, which is https, or http on a loopback address
// only, as OpenBao's development server is.
func newClient(address, token string) (*client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("openbao: address %q is not a URL such as https://bao.example.com:8200", address)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, fmt.Errorf("openbao: address %q is not https, or http on a loopback address", address)
	}
	if token == "" {
		return nil, errors.New("openbao: the token is empty")
	}
	u.Path = ""
	return &client{base: u, token: token, http: &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second},
		// A redirect could carry the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// do calls method on path, under /v1/, with body as JSON when it is not
// nil, and decodes the answer into out when it is not nil. wrapTTL, when
// not empty, asks OpenBao to wrap the answer for that long.
func (c *client) do(ctx context.Context, method, path, wrapTTL string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base.ResolveReference(&url.URL{Path: "/v1/" + strings.TrimPrefix(path, "/")})
	// The host is the OpenBao address an admin granted, checked in
	// newClient, and the path one of the plugin's own.
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd) //nolint:gosec // see above
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", c.token)
	req.Header.Set("X-Vault-Request", "true")
	if wrapTTL != "" {
		req.Header.Set("X-Vault-Wrap-TTL", wrapTTL)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req) //nolint:gosec // the admin's OpenBao, as above
	if err != nil {
		return fmt.Errorf("openbao: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("openbao: %s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		// OpenBao's errors name paths and reasons, never a secret.
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(b, &e)
		return fmt.Errorf("%w: %s %s: %d %s", ErrRefused, method, path, resp.StatusCode, strings.Join(e.Errors, "; "))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", ErrRefused, method, path, err)
	}
	return nil
}
