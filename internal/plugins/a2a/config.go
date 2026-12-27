package a2a

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// agent is one A2A agent the plugin speaks for.
type agent struct {
	customer, name string
	wire           wire
	saidDown       atomic.Bool
	saidID         sync.Once // that an id is too long

	mu  sync.Mutex
	had []string // see remember
}

// say writes to the broker's log when the agent goes out of reach, and when it
// is back, once each.
func (a *agent) say(err error) {
	if a.saidDown.Swap(err != nil) == (err != nil) {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "a2a: agent %s/%s cannot be asked: %v\n", a.customer, a.name, err)
		return
	}
	fmt.Fprintf(os.Stderr, "a2a: agent %s/%s answers again\n", a.customer, a.name)
}

// jsonRPC marks the address of an agent that speaks the JSON-RPC binding.
const jsonRPC = "jsonrpc+"

// parseAgents reads the agents grant and the tokens that go with it. No error
// holds a token.
func parseAgents(agents, tokens string, client *http.Client) ([]*agent, error) {
	token, err := parseTokens(tokens)
	if err != nil {
		return nil, err
	}
	var out []*agent
	seen := map[string]bool{}
	for _, f := range strings.Fields(agents) {
		who, address, _ := strings.Cut(f, "=")
		customer, name, ok := strings.Cut(who, "/")
		if !ok || customer == "" || name == "" || strings.Contains(name, "/") || address == "" {
			return nil, fmt.Errorf("agents: %q is not customer/NAME=ADDRESS", who)
		}
		if seen[who] {
			return nil, fmt.Errorf("agents: %s is named twice", who)
		}
		seen[who] = true
		plain, rpc := strings.CutPrefix(address, jsonRPC)
		u, err := url.Parse(plain)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
			return nil, fmt.Errorf("agents: the address of %s is not an https address, or an http one of this machine, with no user, query or fragment", who)
		}
		h := &transport{client: client, base: strings.TrimSuffix(u.String(), "/"), token: token[who].token}
		delete(token, who)
		a := &agent{customer: customer, name: name, wire: rest{h}}
		if rpc {
			a.wire = jsonrpc{h}
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errors.New("agents: names no agent")
	}
	for _, t := range token {
		return nil, fmt.Errorf("tokens: entry %d is of an agent that is not in agents", t.entry)
	}
	return out, nil
}

// granted is an agent's token, and which entry of the tokens grant it is.
type granted struct {
	token string
	entry int
}

// parseTokens reads the tokens by agent. Its errors name an entry by its
// number alone: a mistyped one may have a token anywhere in it.
func parseTokens(tokens string) (map[string]granted, error) {
	out := map[string]granted{}
	for i, f := range strings.Fields(tokens) {
		who, token, ok := strings.Cut(f, "=")
		if !ok || token == "" || !strings.Contains(who, "/") {
			return nil, fmt.Errorf("tokens: entry %d is not customer/NAME=TOKEN", i+1)
		}
		if _, ok := out[who]; ok {
			return nil, fmt.Errorf("tokens: entry %d names an agent that has one already", i+1)
		}
		out[who] = granted{token, i + 1}
	}
	return out, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
