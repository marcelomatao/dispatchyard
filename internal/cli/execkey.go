package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// keyEnvPrefix starts the name of each variable a model call's key is put
// in, unless --key-env names them.
const keyEnvPrefix = "DISPATCHYARD_KEY_"

// unwrapKey trades a wrap for the key it holds, at the vault's address,
// which must be https, or http on a loopback address.
func unwrapKey(ctx context.Context, address, wrapped string) (map[string]string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return nil, fmt.Errorf("the broker named the vault %q, which is not https, or http on a loopback address", address)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+u.Host+"/v1/sys/wrapping/unwrap", nil)
	if err != nil {
		return nil, err
	}
	req.URL.Scheme = u.Scheme
	req.Header.Set("X-Vault-Token", wrapped)
	req.Header.Set("X-Vault-Request", "true")
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := doJSON(client, req, &out); err != nil {
		return nil, fmt.Errorf("the vault did not give the key: %w", err)
	}
	fields := map[string]string{}
	for k, v := range out.Data {
		if s, ok := v.(string); ok {
			fields[k] = s
		}
	}
	if len(fields) == 0 {
		return nil, errors.New("the vault's key has no text field")
	}
	return fields, nil
}

var (
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	notEnvChar = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// keyEnv returns env with the key's fields added: each field as
// DISPATCHYARD_KEY_ and its name in capitals, or, with names (NAME=FIELD
// each), each named field as its NAME only. Variables of those names
// already in env are replaced, and any other DISPATCHYARD_KEY_ variable
// in env is dropped, so the step holds this key's fields only. It refuses
// two fields that would get one name, and a name that decides what the
// step runs, such as PATH or LD_PRELOAD.
func keyEnv(env []string, fields map[string]string, names []string) ([]string, error) {
	add := map[string]string{}
	if len(names) == 0 {
		from := map[string]string{}
		for f, v := range fields {
			name := keyEnvPrefix + strings.ToUpper(notEnvChar.ReplaceAllString(f, "_"))
			if other, ok := from[name]; ok {
				return nil, fmt.Errorf("the key's fields %q and %q would both be %s: name them with --key-env", other, f, name)
			}
			from[name], add[name] = f, v
		}
	}
	for _, n := range names {
		name, field, ok := strings.Cut(n, "=")
		v, has := fields[field]
		switch {
		case !ok || !envName.MatchString(name):
			return nil, fmt.Errorf("--key-env %q is not NAME=FIELD, such as OPENAI_API_KEY=api_key", n)
		case runsTheStep(name):
			return nil, fmt.Errorf("--key-env %s: that variable decides what the step runs; name another", name)
		case !has:
			return nil, fmt.Errorf("--key-env %s: the key has no field %q", name, field)
		}
		add[name] = v
	}
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, replaced := add[name]
		return replaced || strings.HasPrefix(name, keyEnvPrefix)
	})
	for name, v := range add {
		out = append(out, name+"="+v)
	}
	return out, nil
}

// runsTheStep reports whether variable name decides which program runs or
// what it loads.
func runsTheStep(name string) bool {
	u := strings.ToUpper(name)
	return u == "PATH" || strings.HasPrefix(u, "LD_") || strings.HasPrefix(u, "DYLD_")
}

// doJSON sends req and decodes a 200 answer into out; any other answer is
// an error with its first line, which names no secret.
func doJSON(client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req) //nolint:gosec // the broker or vault the caller named
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
		return &refusal{status: resp.Status, code: resp.StatusCode, header: resp.Header, line: cleanLine(line)}
	}
	return json.Unmarshal(b, out)
}

// refusal is an answer other than 200: its status, headers and first
// line, made safe to print.
type refusal struct {
	status string
	code   int
	header http.Header
	line   string
}

func (r *refusal) Error() string { return r.status + ": " + r.line }

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
