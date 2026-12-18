package answer

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clientFixturesFile holds the shared client fixtures (P1-26): every case of
// testdata/vectors.json in the form a client gets it over the wire, with more
// cases for the level limits, the blocker's copy and the trusted keys. The Go
// SDK, the Python client and the TypeScript client must each give every case
// its verdict; this file's tests keep the fixtures in step with Verify.
const clientFixturesFile = "../../../testdata/clients/answers.json"

// clientFixtures is the fixtures file. See testdata/clients/README.md.
type clientFixtures struct {
	Comment     string          `json:"comment"`
	Spec        string          `json:"spec"`
	Verdicts    []clientVerdict `json:"verdicts"`
	Keys        []vectorKey     `json:"keys"`
	Cases       []clientCase    `json:"cases"`
	RaisedCases []raisedCase    `json:"raised_cases"`
	KeyCases    []keyCase       `json:"key_cases"`
}

type clientVerdict struct {
	Verdict string `json:"verdict"`
	Meaning string `json:"meaning"`
}

// trustedKey is a key a case trusts: an id and a public key, as a client's
// configuration pins them.
type trustedKey struct {
	ID        string `json:"id"`
	PublicKey string `json:"public_key"` // standard base64 of the 32 raw bytes
}

// clientCase is one answer to check: the agent waits on BlockerID, holds the
// broker's copy of it (version 2 of wait_for_answer's blocker object), gets
// Answer, and checks it at Now trusting TrustedKeys only.
type clientCase struct {
	Name        string       `json:"name"`
	From        string       `json:"from"`
	BlockerID   string       `json:"blocker_id"`
	Blocker     BlockerWire  `json:"blocker"`
	Answer      Wire         `json:"answer"`
	TrustedKeys []trustedKey `json:"trusted_keys"`
	Now         string       `json:"now"`
	Verdict     string       `json:"verdict"`
}

// raisedCase is a broker's copy of a blocker, checked against what the agent
// raised: the same text, apart from secrets the broker masked.
type raisedCase struct {
	Name      string      `json:"name"`
	Raised    raisedInput `json:"raised"`
	BlockerID string      `json:"blocker_id"`
	Blocker   BlockerWire `json:"blocker"`
	Verdict   string      `json:"verdict"`
}

// raisedInput is the content of a raise_blocker call.
type raisedInput struct {
	Question string           `json:"question"`
	Options  []string         `json:"options,omitempty"`
	HoldsUp  string           `json:"holds_up"`
	Evidence []vectorEvidence `json:"evidence,omitempty"`
	Level    string           `json:"level"`
}

// keyCase is a key a client is told to trust; it must refuse one whose id is
// not the id of its key, or that is not an Ed25519 public key.
type keyCase struct {
	Name    string     `json:"name"`
	Key     trustedKey `json:"key"`
	Verdict string     `json:"verdict"`
}

// clientVerdicts are the verdicts, in the order a client checks; refusals
// are the vectors' results under the same names.
func clientVerdicts() []clientVerdict {
	out := []clientVerdict{{"accept", "every check passes: the agent may act on the answer"}}
	for _, r := range results {
		out = append(out, clientVerdict{r.want, r.meaning})
	}
	return out
}

func verdictOf(err error) string {
	if err == nil {
		return "accept"
	}
	return wantOf(err)
}

func readVectors(t *testing.T) vectors {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(vectorsFile))
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// wire returns vb as the broker sends it, keeping its times as written, so
// a client meets offsets and nine-digit fractions.
func (vb vectorBlocker) wire(fingerprint string) BlockerWire {
	w := BlockerWire{
		Customer: vb.Customer, Level: vb.Level, Question: vb.Question, Options: vb.Options,
		HoldsUp: vb.HoldsUp, Fingerprint: fingerprint,
	}
	for _, ev := range vb.Evidence {
		w.Evidence = append(w.Evidence, EvidenceWire(ev))
	}
	return w
}

func publicOf(keys ...vectorKey) []trustedKey {
	out := make([]trustedKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, trustedKey{ID: k.ID, PublicKey: k.PublicKey})
	}
	return out
}

func buildClientFixtures(t *testing.T) clientFixtures {
	t.Helper()
	v := readVectors(t)
	trusted := publicOf(v.TrustedKeys...)
	f := clientFixtures{
		Comment: "Shared client fixtures (P1-26) for checking signed answers as SPEC.md says. " +
			"TEST KEYS ONLY: their seeds are public, so nothing may trust them. See README.md " +
			"for how a client runs them.",
		Spec:     "internal/blocker/answer/SPEC.md",
		Verdicts: clientVerdicts(),
		Keys:     append(append([]vectorKey(nil), v.TrustedKeys...), v.UntrustedKeys...),
	}
	for _, c := range v.Cases {
		verdict := c.Want
		if verdict == "ok" {
			verdict = "accept"
		}
		f.Cases = append(f.Cases, clientCase{
			Name: c.Name, From: "vectors.json", BlockerID: c.Blocker.ID,
			Blocker: c.Blocker.wire(c.Fingerprint), Answer: c.Answer,
			TrustedKeys: trusted, Now: c.Now, Verdict: verdict,
		})
	}
	f.Cases = append(f.Cases, moreClientCases(t, v)...)
	f.RaisedCases = raisedCases(t)
	f.KeyCases = keyCases(t, v)
	return f
}

// The fixtures file is what the vectors and this file make today. Run with
// -update to rewrite it after a deliberate change, which every client must
// follow.
func TestClientFixturesFileIsCurrent(t *testing.T) {
	data, err := json.MarshalIndent(buildClientFixtures(t), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.FromSlash(clientFixturesFile)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test data, public
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil { //nolint:gosec // test data, public
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("%s is not what the vectors make; run go test ./internal/blocker/answer "+
			"-run TestClientFixturesFileIsCurrent -update", clientFixturesFile)
	}
}

func readClientFixtures(t *testing.T) clientFixtures {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(clientFixturesFile))
	if err != nil {
		t.Fatal(err)
	}
	var f clientFixtures
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	return f
}

// keysOf returns the set trusting keys, or the error NewKeys refuses them
// with.
func keysOf(keys []trustedKey) (*Keys, error) {
	pubs := make([]PublicKey, 0, len(keys))
	for _, k := range keys {
		raw, err := base64.StdEncoding.Strict().DecodeString(k.PublicKey)
		if err != nil {
			return nil, errors.Join(ErrInvalid, err)
		}
		pubs = append(pubs, PublicKey{ID: k.ID, Key: ed25519.PublicKey(raw)})
	}
	return NewKeys(pubs...)
}

// checkAsClient is what a client does with a case, with the broker's own
// code: read the blocker's copy, read the answer, verify it.
func checkAsClient(c clientCase) error {
	keys, err := keysOf(c.TrustedKeys)
	if err != nil {
		return err
	}
	b, err := ParseBlockerWire(c.BlockerID, c.Blocker)
	if err != nil {
		return err
	}
	a, err := ParseWire(c.Answer)
	if err != nil {
		return err
	}
	now, err := parseTime(c.Now)
	if err != nil {
		return err
	}
	return Verify(a, b, now, keys)
}

// The broker's own Verify gives every case in the fixtures its verdict, so
// the fixtures cannot drift from the broker.
func TestClientFixturesAgreeWithVerify(t *testing.T) {
	f := readClientFixtures(t)
	if !strings.Contains(f.Comment, "TEST KEYS ONLY") {
		t.Error("the file does not mark its keys as test keys")
	}
	var names []string
	for _, v := range f.Verdicts {
		names = append(names, v.Verdict)
	}
	seen := map[string]bool{}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if seen[c.Name] {
				t.Errorf("two cases are named %q", c.Name)
			}
			seen[c.Name] = true
			if got := verdictOf(checkAsClient(c)); got != c.Verdict {
				t.Errorf("Verify gives %s, the fixture says %s", got, c.Verdict)
			}
		})
	}
	covered := map[string]bool{}
	for _, c := range f.Cases {
		covered[c.Verdict] = true
	}
	for _, n := range names {
		if !covered[n] {
			t.Errorf("no case has the verdict %s", n)
		}
	}
}

// Every seed in the file makes the key it is listed with: the keys are
// test keys, and a client can sign new cases with them.
func TestClientFixturesKeysAreTheTestKeys(t *testing.T) {
	for _, k := range readClientFixtures(t).Keys {
		seed, err := hex.DecodeString(k.TestSeed)
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewSigner(seed)
		if err != nil {
			t.Fatal(err)
		}
		if got := base64.StdEncoding.EncodeToString(s.PublicKey().Key); s.KeyID() != k.ID || got != k.PublicKey {
			t.Errorf("seed %s makes %s %s, the file says %s %s", k.TestSeed, s.KeyID(), got, k.ID, k.PublicKey)
		}
	}
}
