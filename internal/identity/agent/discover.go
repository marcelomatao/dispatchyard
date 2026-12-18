package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Limits on what the broker fetches from an authorization server.
const (
	// fetchTimeout bounds one fetch of a metadata document or key set.
	fetchTimeout = 10 * time.Second
	// maxDocBytes bounds a metadata document or key set.
	maxDocBytes = 256 << 10
	// maxRedirects bounds the redirects followed for one fetch.
	maxRedirects = 3
)

// newHTTPClient returns a copy of c, or of a new client when c is nil, that
// gives up after fetchTimeout and follows only a few redirects, all to https.
func newHTTPClient(c *http.Client) *http.Client {
	var cc http.Client
	if c != nil {
		cc = *c
	}
	if cc.Timeout == 0 || cc.Timeout > fetchTimeout {
		cc.Timeout = fetchTimeout
	}
	cc.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != "https" {
			return errors.New("redirect away from https")
		}
		return nil
	}
	return &cc
}

// discover reads the metadata of the authorization server issuer from the well-known
// URLs, in the order the MCP authorization spec gives, and returns its
// jwks_uri. A document whose issuer is not exactly issuer is not used
// (RFC 8414 section 3.3, OpenID Connect Discovery section 4.3).
func discover(ctx context.Context, client *http.Client, issuer string) (string, error) {
	var errs []error
	for _, u := range metadataURLs(issuer) {
		var doc struct {
			Issuer  string `json:"issuer"`
			JWKSURI string `json:"jwks_uri"`
		}
		err := getJSON(ctx, client, u, &doc)
		switch {
		case err != nil:
		case doc.Issuer != issuer:
			err = errors.New("metadata names another issuer")
		case checkHTTPS(doc.JWKSURI) != nil:
			err = errors.New("jwks_uri is not an https URL")
		default:
			return doc.JWKSURI, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", u, err))
	}
	return "", fmt.Errorf("agent: discover the keys of %s: %w", issuer, errors.Join(errs...))
}

// metadataURLs returns the URLs of an issuer's metadata to try, in order.
func metadataURLs(issuer string) []string {
	u, err := url.Parse(issuer)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if path == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
		origin + path + "/.well-known/openid-configuration",
	}
}

// getJSON fetches the JSON document at uri into dst, refusing anything but
// a 200 answer of at most maxDocBytes.
func getJSON(ctx context.Context, client *http.Client, uri string, dst any) error {
	if err := checkHTTPS(uri); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	// The body is only read, so a failed close loses nothing.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDocBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxDocBytes {
		return fmt.Errorf("document over %d bytes", maxDocBytes)
	}
	return json.Unmarshal(b, dst)
}
