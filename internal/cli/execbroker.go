package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// brokerOptions say how exec reaches the broker to start a model call: on
// a local broker's MCP socket, or at a cluster's broker as the agent whose
// token is in a file.
type brokerOptions struct {
	socket, broker, tokenFile, caFile string
	// stepKey is the file of the key to sign a step with that a runner
	// runs, or empty to sign none.
	stepKey string
	// vault is how the step gets its model call's key itself.
	vault vaultOptions
	// brokerKey takes a key that a cluster's broker names, which whoever
	// took the broker over could trade first or choose.
	brokerKey bool
}

func (o brokerOptions) set() bool { return o.socket != "" || o.broker != "" }

// startModelCall asks the broker to start lease id, which holds a model
// account, and returns its answer: the wrap of the step's key, if any. With
// own, the step has its key: the broker is told its id and issues none.
func startModelCall(ctx context.Context, o brokerOptions, id string, own *ownKey) (mcptransport.LeaseStarted, error) {
	client, base, token, err := o.client()
	if err != nil {
		return mcptransport.LeaseStarted{}, err
	}
	in := mcptransport.LeaseStartRequest{LeaseID: id}
	if own != nil {
		in.KeyID, in.KeyExpiresAt = own.lease.ID, own.lease.ExpiresAt
	}
	body, err := json.Marshal(in)
	if err != nil {
		return mcptransport.LeaseStarted{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+mcptransport.LeaseStartPath, bytes.NewReader(body))
	if err != nil {
		return mcptransport.LeaseStarted{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	var out mcptransport.LeaseStarted
	if err := doJSON(client, req, &out); err != nil {
		if r, ok := errors.AsType[*refusal](err); ok && r.code == http.StatusConflict &&
			r.header.Get(mcptransport.HoldsHeader) != "" {
			if r.header.Get(mcptransport.HoldsHeader) == mcptransport.HoldsHere {
				return mcptransport.LeaseStarted{}, errHoldsHere
			}
			return mcptransport.LeaseStarted{}, errHoldsMachine
		}
		return mcptransport.LeaseStarted{}, fmt.Errorf("the broker did not start lease %s: %w", id, err)
	}
	return out, nil
}

// errHoldsMachine is the broker's word that a lease holds a machine, so
// that its step is run there, by the broker's runner for that machine.
var errHoldsMachine = errors.New("the lease holds a machine")

// client returns the HTTP client and base URL that reach the broker, and
// the agent's token for a cluster's broker.
func (o brokerOptions) client() (*http.Client, string, string, error) {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if o.socket != "" {
		var d net.Dialer
		return &http.Client{Timeout: time.Minute, CheckRedirect: noRedirect, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.DialContext(ctx, "unix", o.socket) },
		}}, "http://localhost", "", nil
	}
	u, err := url.Parse(o.broker)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" && u.Path != "/" {
		return nil, "", "", fmt.Errorf("--broker %q is not an https URL with no path, such as https://dispatchyard.example.com", o.broker)
	}
	if o.tokenFile == "" {
		return nil, "", "", errors.New("--broker needs --token-file, the agent's access token for the broker")
	}
	tok, err := os.ReadFile(o.tokenFile)
	if err != nil {
		return nil, "", "", fmt.Errorf("read the agent's token: %w", err)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13}
	if o.caFile != "" {
		pem, err := os.ReadFile(o.caFile)
		if err != nil {
			return nil, "", "", fmt.Errorf("read --ca-file: %w", err)
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, "", "", errors.New("--ca-file holds no PEM certificate")
		}
	}
	return &http.Client{Timeout: time.Minute, CheckRedirect: noRedirect, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: cfg, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 30 * time.Second,
	}}, "https://" + u.Host, strings.TrimSpace(string(tok)), nil
}
