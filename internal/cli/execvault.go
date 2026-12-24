package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// vaultURL checks a vault's address: https, or http on a loopback address.
func vaultURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return nil, errors.New("not https, or http on a loopback address")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// callVault calls method on path, under /v1/ at base, with token unless it
// is empty, and body as JSON unless it is nil.
func callVault(ctx context.Context, base *url.URL, method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base.JoinPath("v1", path).String(), rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	req.Header.Set("X-Vault-Request", "true")
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return doJSON(client, req, out)
}

// textFields are a key's text fields; a key with none is an error.
func textFields(data map[string]any) (map[string]string, error) {
	fields := map[string]string{}
	for k, v := range data {
		if s, ok := v.(string); ok {
			fields[k] = s
		}
	}
	if len(fields) == 0 {
		return nil, errors.New("the vault's key has no text field")
	}
	return fields, nil
}
