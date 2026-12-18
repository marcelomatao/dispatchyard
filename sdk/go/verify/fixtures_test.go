package verify

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The shared client fixtures (testdata/clients/README.md), read as any
// client reads them: from the JSON alone.
const fixturesFile = "../../../testdata/clients/answers.json"

type fixtures struct {
	Comment  string `json:"comment"`
	Spec     string `json:"spec"`
	Verdicts []struct {
		Verdict string `json:"verdict"`
		Meaning string `json:"meaning"`
	} `json:"verdicts"`
	Keys []struct {
		ID        string `json:"id"`
		PublicKey string `json:"public_key"`
		TestSeed  string `json:"test_only_seed"`
	} `json:"keys"`
	Cases       []fixtureCase `json:"cases"`
	RaisedCases []raisedCase  `json:"raised_cases"`
	KeyCases    []keyCase     `json:"key_cases"`
}

type fixtureKey struct {
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
}

type fixtureCase struct {
	Name        string          `json:"name"`
	From        string          `json:"from"`
	BlockerID   string          `json:"blocker_id"`
	Blocker     json.RawMessage `json:"blocker"`
	Answer      json.RawMessage `json:"answer"`
	TrustedKeys []fixtureKey    `json:"trusted_keys"`
	Now         string          `json:"now"`
	Verdict     string          `json:"verdict"`
}

type raisedCase struct {
	Name      string          `json:"name"`
	Raised    json.RawMessage `json:"raised"`
	BlockerID string          `json:"blocker_id"`
	Blocker   json.RawMessage `json:"blocker"`
	Verdict   string          `json:"verdict"`
}

type keyCase struct {
	Name    string     `json:"name"`
	Key     fixtureKey `json:"key"`
	Verdict string     `json:"verdict"`
}

func readFixtures(t *testing.T) fixtures {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(fixturesFile))
	if err != nil {
		t.Fatal(err)
	}
	var f fixtures
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 || len(f.RaisedCases) == 0 || len(f.KeyCases) == 0 {
		t.Fatal("the fixtures file has an empty list")
	}
	return f
}

// keysOf returns the set the fixture keys make, or the error refusing them.
func keysOf(keys []fixtureKey) (*Keys, error) {
	var ks []Key
	for _, k := range keys {
		key, err := ParseKey(k.ID, k.PublicKey)
		if err != nil {
			return nil, err
		}
		ks = append(ks, key)
	}
	return NewKeys(ks...)
}
