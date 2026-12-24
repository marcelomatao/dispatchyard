//go:build integration

package mcpv3_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
)

var update = flag.Bool("update", false, "add new schemas to testdata/published.golden")

// publishedFile lists every schema this version has published, as its $id
// and the SHA-256 of its compacted JSON.
const publishedFile = "testdata/published.golden"

// A published schema never changes: agents built against it rely on it. A
// changed schema is a new version, in a new directory with a new $id. So
// this test fails for a schema whose $id is published with another digest,
// and -update never rewrites a published line: it only adds new schemas,
// which is a contract change the commit body must name.
func TestIntegrationPublishedSchemasNeverChange(t *testing.T) {
	published := readPublished(t)
	current := currentDigests(t)

	var added []string
	for id, digest := range current {
		was, ok := published[id]
		switch {
		case !ok && *update:
			added = append(added, id+" "+digest)
		case !ok:
			t.Errorf("%s is not published yet: run go test -tags=integration -update "+
				"in this directory, and say in the commit body that it adds a schema", id)
		case was != digest:
			t.Errorf("%s changed after it was published (digest %s, published %s): "+
				"leave it as it was and put the change in a new version, with a new $id", id, digest, was)
		}
	}
	for id := range published {
		if _, ok := current[id]; !ok {
			t.Errorf("%s is published but gone: a published schema stays while agents may use it", id)
		}
	}
	if len(added) == 0 || t.Failed() {
		return
	}
	slices.Sort(added)
	f, err := os.OpenFile(publishedFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Join(added, "\n") + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	t.Logf("published %d new schemas:\n%s", len(added), strings.Join(added, "\n"))
}

// The test's own check: a schema changed in place is caught.
func TestIntegrationAChangedSchemaIsCaught(t *testing.T) {
	published := readPublished(t)
	tools, err := mcpv3.Changed()
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(tools[0].Input, []byte(`"maxLength": 128`), []byte(`"maxLength": 129`), 1)
	if bytes.Equal(changed, tools[0].Input) {
		t.Fatal("the test could not change the schema")
	}
	if digest(t, changed) == published[idOf(t, tools[0].Input)] {
		t.Error("a changed schema has the published digest")
	}
}

func readPublished(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(publishedFile)
	if os.IsNotExist(err) && *update {
		return map[string]string{}
	}
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	scan := bufio.NewScanner(bytes.NewReader(b))
	for scan.Scan() {
		id, digest, ok := strings.Cut(scan.Text(), " ")
		if !ok {
			t.Fatalf("%s: malformed line %q", publishedFile, scan.Text())
		}
		if _, dup := out[id]; dup {
			t.Fatalf("%s: %s is listed twice", publishedFile, id)
		}
		out[id] = digest
	}
	return out
}

func currentDigests(t *testing.T) map[string]string {
	t.Helper()
	tools, err := mcpv3.Changed()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, tool := range tools {
		for _, raw := range []json.RawMessage{tool.Input, tool.Output} {
			out[idOf(t, raw)] = digest(t, raw)
		}
	}
	return out
}

func idOf(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var head struct {
		ID string `json:"$id"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.ID == "" {
		t.Fatalf("a schema has no $id: %v", err)
	}
	return head.ID
}

func digest(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(compact.Bytes())
	return hex.EncodeToString(sum[:])
}
