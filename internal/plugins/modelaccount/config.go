package modelaccount

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

// maxModels is the most models one account may list.
const maxModels = 32

var (
	namePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
)

// accountConfig is one entry of the accounts grant.
type accountConfig struct {
	// Provider is "anthropic", "openai" or "openrouter".
	Provider string `json:"provider"`
	// Key is the path of its key at OpenBao, and Field the field that holds
	// it there, "value" when empty.
	Key   string `json:"key"`
	Field string `json:"field"`
	// Models are the ones the broker may call, as the provider names them.
	Models []string `json:"models"`
	// Agents says that agents' model calls may use it too, with keys that
	// the vault plugin has under the same name.
	Agents bool `json:"agents"`
	// Address is used in place of the provider's own, such as a proxy's:
	// https, or http on a loopback address.
	Address string `json:"address"`
}

// parseAccounts reads the accounts grant.
func parseAccounts(grant string, keys *openbao.Keys) (map[string]*account, error) {
	var in map[string]accountConfig
	dec := json.NewDecoder(bytes.NewReader([]byte(grant)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || len(in) == 0 {
		return nil, errors.New("modelaccount: accounts is not a JSON object of each account to its provider, key and models")
	}
	out := make(map[string]*account, len(in))
	for id, c := range in {
		a, err := newAccount(id, c, keys)
		if err != nil {
			return nil, fmt.Errorf("modelaccount: account %q: %w", id, err)
		}
		out[id] = a
	}
	return out, nil
}

func newAccount(id string, c accountConfig, keys *openbao.Keys) (*account, error) {
	customer, name, ok := plugins.GrantName(id)
	if !ok || !namePattern.MatchString(name) {
		return nil, errors.New("its name is not lower-case letters, digits, _ and -, " +
			"after its customer and a slash if it is one customer's")
	}
	p, ok := providers[c.Provider]
	if !ok {
		return nil, fmt.Errorf("provider %q is not anthropic, openai or openrouter", c.Provider)
	}
	if !openbao.KeyPath(c.Key) {
		return nil, errors.New("key is not a path at OpenBao, such as secret/data/models/anthropic")
	}
	if len(c.Models) == 0 || len(c.Models) > maxModels {
		return nil, fmt.Errorf("it lists %d models, want 1 to %d", len(c.Models), maxModels)
	}
	for _, m := range c.Models {
		if !modelPattern.MatchString(m) {
			return nil, fmt.Errorf("%q is not a model's name", m)
		}
	}
	address := c.Address
	if address == "" {
		address = p.address()
	}
	base, err := parseAddress(address)
	if err != nil {
		return nil, err
	}
	field := c.Field
	if field == "" {
		field = "value"
	}
	return &account{
		customer: customer, name: name, provider: c.Provider, api: p, base: base, models: c.Models, agents: c.Agents,
		key: keySource{keys: keys, path: c.Key, field: field},
	}, nil
}

// parseAddress checks an address: https, or http on a loopback address, and
// no user, query or fragment.
func parseAddress(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, fmt.Errorf("address %q is not https, or http on a loopback address", s)
	}
	return u, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
