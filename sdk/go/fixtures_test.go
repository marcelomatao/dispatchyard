package dispatchyard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// The shared client fixtures (testdata/clients): the cases this package's
// tests send through a fake broker.
type fixtures struct {
	Keys []struct {
		ID        string `json:"id"`
		PublicKey string `json:"public_key"`
	} `json:"keys"`
	Cases []struct {
		Name        string         `json:"name"`
		BlockerID   string         `json:"blocker_id"`
		Blocker     verify.Blocker `json:"blocker"`
		Answer      verify.Answer  `json:"answer"`
		TrustedKeys []struct {
			ID        string `json:"id"`
			PublicKey string `json:"public_key"`
		} `json:"trusted_keys"`
		Now     string `json:"now"`
		Verdict string `json:"verdict"`
	} `json:"cases"`
}

func readFixtures(t *testing.T) fixtures {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash("../../testdata/clients/answers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f fixtures
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// testKey is the fixtures' first test key, the one their answers are
// signed with.
func testKey(t *testing.T) verify.Key {
	t.Helper()
	k := readFixtures(t).Keys[0]
	key, err := verify.ParseKey(k.ID, k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
