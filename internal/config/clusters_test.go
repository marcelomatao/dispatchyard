package config

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode/kubenodetest"
)

func TestLoadMachineClusters(t *testing.T) {
	if v, err := LoadMachineClusters(""); v != nil || err != nil {
		t.Errorf("no file: %v, %v; want none", v, err)
	}
	c := kubenodetest.New(t, "east", "acme")
	entry := map[string]string{
		"name": c.Name, "issuer": c.Issuer, "keys_file": c.KeysFile, "audience": c.Audience,
		"service_account": c.ServiceAccount, "customer": string(c.Customer),
	}
	file := func(change func(map[string]string)) string {
		e := map[string]string{}
		for k, v := range entry {
			e[k] = v
		}
		change(e)
		b, err := json.Marshal(map[string]any{"clusters": []any{e}})
		if err != nil {
			t.Fatal(err)
		}
		return writeFile(t, string(b))
	}
	v, err := LoadMachineClusters(file(func(map[string]string) {}))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := v.Verify(c.Token(t, "node-1", time.Now())); err != nil || n.Name != "node-1" || n.Customer != "acme" {
		t.Errorf("a node's token: %+v, %v", n, err)
	}
	for name, tt := range map[string]struct{ path, why string }{
		"not JSON":       {writeFile(t, "{"), "machine_clusters_file"},
		"no clusters":    {writeFile(t, `{"clusters": []}`), "lists no clusters"},
		"another key":    {writeFile(t, `{"Clusters": []}`), "unknown key"},
		"an unknown key": {file(func(e map[string]string) { e["trust"] = "all" }), "unknown key"},
		"no customer":    {file(func(e map[string]string) { delete(e, "customer") }), "customer is not set"},
		"a customer in upper case": {
			file(func(e map[string]string) { e["customer"] = "Acme" }), `cluster 1: customer "Acme" is not a customer's id`,
		},
		"no audience":  {file(func(e map[string]string) { delete(e, "audience") }), "audience"},
		"no keys file": {file(func(e map[string]string) { e["keys_file"] = "/nonexistent" }), "keys_file"},
	} {
		if v, err := LoadMachineClusters(tt.path); v != nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s: %v, %v; want ErrInvalid with %q", name, v, err, tt.why)
		}
	}
}
