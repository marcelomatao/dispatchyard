package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// maxAgentField bounds each value in the agents file.
const maxAgentField = 256

// Agent is one registered agent: the OAuth client an authorization server
// knows it by, and the person and customer it belongs to. An agent's
// identity is the pair of Issuer and ClientID, since client ids are unique
// only within the authorization server that issued them.
type Agent struct {
	// Name is the agent's id in the broker, unique in the file.
	Name string `json:"name"`
	// Issuer is the issuer URL of the authorization server that issues the
	// agent's tokens; it must be one of agent_auth_servers.
	Issuer string `json:"issuer"`
	// ClientID is the agent's OAuth client id at Issuer.
	ClientID string `json:"client_id"`
	// Owner is the person responsible for the agent.
	Owner string `json:"owner"`
	// Customer is the id of the customer the agent works for.
	Customer string `json:"customer"`
}

// agentsFile is the JSON form of the agents file.
type agentsFile struct {
	Agents []Agent `json:"agents"`
}

// LoadAgents reads the registry of agents from the JSON file at path, an
// object with one key, "agents", that lists objects with the keys of Agent.
// Every value is required and is at most 256 bytes of printable text with no
// surrounding white space, and Customer is an id as customer.ValidID has it;
// every Issuer must be one of servers; names are
// unique, and so is each pair of Issuer and ClientID. Keys match exactly,
// case included, and an unknown key is an error, as in Load. Every error
// wraps ErrInvalid, and on error LoadAgents returns nil.
func LoadAgents(path string, servers []string) ([]Agent, error) {
	b, err := readSmallFile(path)
	if err != nil {
		return nil, err
	}
	where := "agents_file " + path
	// encoding/json matches keys without regard to case, so check every
	// key exactly first, as readFile does.
	var top map[string]json.RawMessage
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	var p problems
	checkKeys(&p, where, top, []string{"agents"})
	if a, ok := top["agents"]; ok {
		if err := json.Unmarshal(a, &entries); err != nil {
			return nil, fmt.Errorf("%w: %s: agents: %w", ErrInvalid, where, err)
		}
	}
	for i, a := range entries {
		checkKeys(&p, fmt.Sprintf("%s: agent %d", where, i+1), a,
			[]string{"name", "issuer", "client_id", "owner", "customer"})
	}
	if len(p) > 0 {
		return nil, errors.Join(p...)
	}

	var f agentsFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	checkAgentList(&p, where, f.Agents, servers)
	if len(p) > 0 {
		return nil, errors.Join(p...)
	}
	return f.Agents, nil
}

// checkKeys adds a problem for each key of obj that is not in known.
func checkKeys(p *problems, where string, obj map[string]json.RawMessage, known []string) {
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		if !slices.Contains(known, k) {
			p.invalidf("%s: unknown key %q; the keys are %s", where, k, strings.Join(known, ", "))
		}
	}
}

// checkAgentList checks every agent's values, and that names and clients
// are unique.
func checkAgentList(p *problems, file string, agents []Agent, servers []string) {
	if len(agents) == 0 {
		p.invalidf("%s lists no agents: register at least one, "+
			"or leave agents_file unset", file)
		return
	}
	names := make(map[string]bool, len(agents))
	clients := make(map[[2]string]bool, len(agents))
	for i, a := range agents {
		where := fmt.Sprintf("%s: agent %d", file, i+1)
		for _, f := range []struct{ name, v string }{
			{"name", a.Name}, {"issuer", a.Issuer}, {"client_id", a.ClientID},
			{"owner", a.Owner},
		} {
			if msg := badValue(f.v); msg != "" {
				p.invalidf("%s: %s %s", where, f.name, msg)
			}
		}
		if msg := badCustomer(a.Customer); msg != "" {
			p.invalidf("%s: customer %s", where, msg)
		}
		if a.Issuer != "" && !slices.Contains(servers, a.Issuer) {
			p.invalidf("%s: issuer is not one of agent_auth_servers", where)
		}
		if names[a.Name] {
			p.invalidf("%s: name %q is already registered", where, a.Name)
		}
		names[a.Name] = true
		key := [2]string{a.Issuer, a.ClientID}
		if clients[key] {
			p.invalidf("%s: client %q of this issuer is already registered", where, a.ClientID)
		}
		clients[key] = true
	}
}

// badValue says what is wrong with an agent's value, or "" if nothing is.
func badValue(v string) string {
	switch {
	case v == "":
		return "is not set"
	case len(v) > maxAgentField:
		return fmt.Sprintf("is over %d bytes", maxAgentField)
	case strings.TrimSpace(v) != v:
		return "has white space around it"
	case strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }):
		return "holds a character that does not print"
	}
	return ""
}

// badCustomer says what is wrong with a customer's id, or "" if nothing is.
func badCustomer(id string) string {
	switch {
	case id == "":
		return "is not set"
	case !customer.ValidID(eventlog.CustomerID(id)):
		return fmt.Sprintf("%q is not a customer's id: 1 to 63 lower-case letters, digits and hyphens, "+
			"starting with a letter and not ending with a hyphen", id)
	}
	return ""
}
