package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// vaultOptions say how a step gets its model call's key from the vault
// itself, signed in as its agent, so that the broker never can.
type vaultOptions struct {
	address, key, tokenFile, role, mount string
}

func (o *vaultOptions) flags(fs *flag.FlagSet) {
	fs.StringVar(&o.address, "vault", "", "get a model call's key from the OpenBao at this https `URL`, signed in as the agent")
	fs.StringVar(&o.key, "vault-key", "", "the `path` that makes the account's keys at --vault, such as openai/creds/step")
	fs.StringVar(&o.tokenFile, "vault-token-file", "", "the `file` with the agent's token for --vault, one the broker never gets")
	fs.StringVar(&o.role, "vault-role", "dispatchyard-step", "the `role` to sign in to --vault with")
	fs.StringVar(&o.mount, "vault-mount", "jwt", "where --vault's JWT sign-in is mounted, a `path` under auth/")
}

func (o vaultOptions) set() bool { return o.address != "" || o.key != "" || o.tokenFile != "" }

var vaultPath = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)

// ownKey is a model call's key that its step got from the vault itself.
type ownKey struct {
	fields map[string]string
	lease  lease.Key
	// giveUp ends the sign-in the key was made under, and so the key.
	giveUp func(context.Context) error
}

// get signs in to the vault as the agent and reads a new key. brokerToken
// is what the broker is shown: the vault's must be another, or whoever took
// over the broker could sign in with it.
func (o vaultOptions) get(ctx context.Context, brokerToken string) (*ownKey, error) {
	if o.address == "" || o.key == "" || o.tokenFile == "" {
		return nil, errors.New("--vault, --vault-key and --vault-token-file go together")
	}
	for _, p := range []string{o.key, o.mount} {
		if !vaultPath.MatchString(p) || strings.Contains(p, "..") {
			return nil, fmt.Errorf("%q is not a path at the vault, such as openai/creds/step", p)
		}
	}
	base, err := vaultURL(o.address)
	if err != nil {
		return nil, fmt.Errorf("--vault %q is not https, or http on a loopback address", o.address)
	}
	b, err := os.ReadFile(o.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read --vault-token-file: %w", err)
	}
	jwt := strings.TrimSpace(string(b))
	if jwt == "" || jwt == brokerToken {
		return nil, errors.New("--vault-token-file is empty or holds the broker's token: give one for the vault alone, which the broker never sees")
	}
	var in struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	if err := callVault(ctx, base, http.MethodPost, "auth/"+o.mount+"/login", "", map[string]string{"role": o.role, "jwt": jwt}, &in); err != nil {
		return nil, fmt.Errorf("sign in to the vault: %w", err)
	}
	if in.Auth.Token == "" {
		return nil, errors.New("sign in to the vault: it gave no token")
	}
	k := &ownKey{giveUp: func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return callVault(ctx, base, http.MethodPost, "auth/token/revoke-self", in.Auth.Token, nil, nil)
	}}
	if err := k.read(ctx, base, o.key, in.Auth.Token); err != nil {
		return nil, errors.Join(err, k.giveUp(ctx))
	}
	return k, nil
}

func (k *ownKey) read(ctx context.Context, base *url.URL, path, token string) error {
	var out struct {
		LeaseID       string         `json:"lease_id"`
		LeaseDuration int64          `json:"lease_duration"`
		Data          map[string]any `json:"data"`
	}
	if err := callVault(ctx, base, http.MethodGet, path, token, nil, &out); err != nil {
		return fmt.Errorf("the vault did not give the key: %w", err)
	}
	if out.LeaseID == "" || out.LeaseDuration <= 0 {
		return fmt.Errorf("%s gave a key that does not expire; a model account needs an engine whose keys do", path)
	}
	k.lease = lease.Key{ID: out.LeaseID, ExpiresAt: time.Now().Add(time.Duration(out.LeaseDuration) * time.Second)}
	var err error
	k.fields, err = textFields(out.Data)
	return err
}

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
	req, err := http.NewRequestWithContext(ctx, method, base.ResolveReference(&url.URL{Path: "/v1/" + path}).String(), rd)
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
