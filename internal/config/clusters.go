package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
)

// clusterEntry is one cluster in the machine clusters file.
type clusterEntry struct {
	Name           string `json:"name"`
	Issuer         string `json:"issuer"`
	KeysFile       string `json:"keys_file"`
	Audience       string `json:"audience"`
	ServiceAccount string `json:"service_account"`
	Customer       string `json:"customer"`
}

// LoadMachineClusters reads the Kubernetes clusters whose nodes join with
// their agents' tokens from the JSON file at path, or returns nil when path
// is empty. The file is an object with one key, "clusters", that lists
// objects with the keys "name", "issuer", "keys_file", "audience",
// "service_account" and "customer", all required (see kubenode.Cluster).
// A customer is an id as customer.ValidID has it.
// Keys match exactly, and an unknown one is an error. Every error about
// what a file holds wraps ErrInvalid.
func LoadMachineClusters(path string) (*kubenode.Verifier, error) {
	if path == "" {
		return nil, nil
	}
	b, err := readSmallFile(path)
	if err != nil {
		return nil, err
	}
	where := "machine_clusters_file " + path
	var top map[string]json.RawMessage
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	var p problems
	checkKeys(&p, where, top, []string{"clusters"})
	if c, ok := top["clusters"]; ok {
		if err := json.Unmarshal(c, &entries); err != nil {
			return nil, fmt.Errorf("%w: %s: clusters: %w", ErrInvalid, where, err)
		}
	}
	for i, e := range entries {
		checkKeys(&p, fmt.Sprintf("%s: cluster %d", where, i+1), e,
			[]string{"name", "issuer", "keys_file", "audience", "service_account", "customer"})
	}
	if len(p) > 0 {
		return nil, errors.Join(p...)
	}
	var f struct {
		Clusters []clusterEntry `json:"clusters"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	if len(f.Clusters) == 0 {
		return nil, fmt.Errorf("%w: %s lists no clusters: list one, or leave machine_clusters_file unset", ErrInvalid, where)
	}
	clusters := make([]kubenode.Cluster, len(f.Clusters))
	for i, c := range f.Clusters {
		if msg := badCustomer(c.Customer); msg != "" {
			return nil, fmt.Errorf("%w: %s: cluster %d: customer %s", ErrInvalid, where, i+1, msg)
		}
		clusters[i] = kubenode.Cluster{
			Name: c.Name, Issuer: c.Issuer, KeysFile: c.KeysFile, Audience: c.Audience,
			ServiceAccount: c.ServiceAccount, Customer: eventlog.CustomerID(c.Customer),
		}
	}
	v, err := kubenode.New(clusters, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	return v, nil
}
