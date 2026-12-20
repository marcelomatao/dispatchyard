package answer

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

const vectorsFile = "testdata/vectors.json"

// vectors is testdata/vectors.json: answers that every client must accept or
// refuse the same way (P1-26). The keys in it are test keys, made from fixed
// seeds, and trusted nowhere.
type vectors struct {
	Comment       string        `json:"comment"`
	TrustedKeys   []vectorKey   `json:"trusted_keys"`
	UntrustedKeys []vectorKey   `json:"untrusted_keys"`
	Debug         vectorDebug   `json:"debug"`
	Cases         []vectorCase  `json:"cases"`
	Results       []vectorLabel `json:"results"`
}

type vectorKey struct {
	ID        string `json:"id"`
	PublicKey string `json:"public_key"` // standard base64 of the 32 raw bytes
	TestSeed  string `json:"test_only_seed"`
}

// vectorDebug holds the intermediate bytes of the first case, for a client
// whose encoder does not match.
type vectorDebug struct {
	Case             string `json:"case"`
	FingerprintInput string `json:"fingerprint_input_hex"`
	SignedBytes      string `json:"signed_bytes_hex"`
	TokenPayload     string `json:"token_payload_hex"`
}

type vectorCase struct {
	Name        string        `json:"name"`
	Blocker     vectorBlocker `json:"blocker"`
	Fingerprint string        `json:"fingerprint"` // of Blocker, in hex
	Answer      Wire          `json:"answer"`
	Now         string        `json:"now"`
	Want        string        `json:"want"`
}

// vectorBlocker is the blocker as the agent knows it: what it raised, masked,
// and the id the broker gave it.
type vectorBlocker struct {
	ID       string           `json:"blocker_id"`
	Customer string           `json:"customer"`
	Level    string           `json:"level"`
	Question string           `json:"question"`
	HoldsUp  string           `json:"holds_up"`
	Options  []string         `json:"options,omitempty"`
	Evidence []vectorEvidence `json:"evidence,omitempty"`
}

type vectorEvidence struct {
	SeenAt string `json:"seen_at"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

type vectorLabel struct {
	Want    string `json:"want"`
	Meaning string `json:"meaning"`
}

// results maps each want to the error Verify or ParseWire returns, first
// match first.
var results = []struct {
	want, meaning string
	err           error
}{
	{"malformed", "the answer or its token is not in the exact form (ParseWire: ErrMalformed)", ErrMalformed},
	{"unknown_key", "the token's key id is not trusted (ErrUnknownKey)", ErrUnknownKey},
	{"other_blocker", "the token names another blocker or customer (ErrOtherBlocker)", ErrOtherBlocker},
	{"changed_blocker", "the blocker's fingerprint is not the token's (ErrChangedBlocker)", ErrChangedBlocker},
	{"bad_signature", "the signature does not verify (ErrBadSignature)", ErrBadSignature},
	{"not_allowed", "the level is not the blocker's, above the answerer's, or one the answerer's kind may not answer (ErrNotAllowed)", ErrNotAllowed},
	{"invalid", "the answer breaks a rule the broker signs by (ErrInvalid)", ErrInvalid},
	{"not_yet_valid", "answered more than a minute after now (ErrNotYetValid)", ErrNotYetValid},
	{"expired", "now is at or after expires_at (ErrExpired)", ErrExpired},
}

func wantOf(err error) string {
	if err == nil {
		return "ok"
	}
	for _, r := range results {
		if errors.Is(err, r.err) {
			return r.want
		}
	}
	return "unexpected: " + err.Error()
}

func (vb vectorBlocker) blocker(t *testing.T) blocker.Blocker {
	t.Helper()
	level, err := blocker.ParseLevel(vb.Level)
	if err != nil {
		t.Fatal(err)
	}
	b := blocker.Blocker{
		ID: vb.ID, Customer: eventlog.CustomerID(vb.Customer), Level: level,
		Question: vb.Question, HoldsUp: vb.HoldsUp, Options: vb.Options,
	}
	for _, ev := range vb.Evidence {
		seen, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		if err != nil {
			t.Fatal(err)
		}
		b.Evidence = append(b.Evidence, blocker.Evidence{SeenAt: seen, Text: ev.Text, Source: ev.Source})
	}
	return b
}

func baseVectorBlocker() vectorBlocker {
	return vectorBlocker{
		ID: "blk_VECTOR1", Customer: "acme", Level: "C",
		Question: "Déployer la version 2.3 en staging ? 🚀", HoldsUp: "the 2.3 release",
		Options: []string{"deploy", "wait"},
		Evidence: []vectorEvidence{
			{SeenAt: "2026-12-18T09:00:00.123456789+01:00", Text: "all 412 tests pass", Source: "ci run 88"},
			{SeenAt: "2026-12-18T08:30:00Z", Text: "staging is idle"},
		},
	}
}

func buildVectors(t *testing.T) vectors {
	t.Helper()
	s, other := testSigner(t), otherSigner(t)
	vnow := formatTime(testNow.Add(time.Minute))
	base := baseVectorBlocker()
	b := base.blocker(t)
	sign := func(change func(*Request)) Answer {
		req := testRequest()
		req.Blocker, req.Option, req.Text = b, "deploy", "go ahead, watch the error rate"
		if change != nil {
			change(&req)
		}
		return mustSign(t, s, req, testNow)
	}
	good := sign(nil)
	var cases []vectorCase
	add := func(name string, vb vectorBlocker, w Wire, now, want string) {
		cases = append(cases, vectorCase{
			Name: name, Blocker: vb, Fingerprint: FingerprintOf(vb.blocker(t)).String(),
			Answer: w, Now: now, Want: want,
		})
	}
	edit := func(a Answer, change func(*Answer)) Wire { change(&a); return a.Wire() }
	blockerEdit := func(change func(*vectorBlocker)) vectorBlocker {
		vb := baseVectorBlocker()
		change(&vb)
		return vb
	}

	add("good: a person chose an option and wrote a text", base, good.Wire(), vnow, "ok")
	add("good: a text only, to a blocker with no options", blockerEdit(func(vb *vectorBlocker) { vb.Options = nil }),
		func() Wire {
			nb := b
			nb.Options = nil
			return sign(func(r *Request) { r.Blocker, r.Option = nb, "" }).Wire()
		}(), vnow, "ok")
	add("good: the local socket's owner, level D", blockerEdit(func(vb *vectorBlocker) { vb.Level = "D" }),
		func() Wire {
			nb := b
			nb.Level = blocker.LevelD
			return sign(func(r *Request) {
				r.Blocker = nb
				r.By = PersonAnswerer(role.LocalOwner("uid=1000"), "local", "1000")
				r.SignIn.Method = LocalSocket
			}).Wire()
		}(), vnow, "ok")
	add("good: a manager agent delegated level C", base, sign(func(r *Request) {
		r.By = Answerer{Kind: ManagerAgent, Name: "release-manager", Issuer: "https://auth.example.com",
			Subject: "client-release-manager", MaxLevel: blocker.LevelC}
		r.SignIn.Method = AgentToken
	}).Wire(), vnow, "ok")
	add("forged: one bit of the signature flipped", base, edit(good, func(a *Answer) {
		a.Signature = append([]byte(nil), a.Signature...)
		a.Signature[0] ^= 1
	}), vnow, "bad_signature")
	add("forged: signed by a key that is not trusted", base, resign(other, good).Wire(), vnow, "unknown_key")
	add("forged: signed by another key under the trusted key's id", base, edit(resign(other, good), func(a *Answer) {
		a.KeyID = s.KeyID()
	}), vnow, "bad_signature")
	add("altered: another option", base, edit(good, func(a *Answer) { a.Option = "wait" }), vnow, "bad_signature")
	add("altered: the expiry pushed back", base, edit(good, func(a *Answer) {
		a.ExpiresAt = a.ExpiresAt.Add(time.Hour)
	}), vnow, "bad_signature")
	add("altered: another answerer named", base, edit(good, func(a *Answer) { a.By.Name = "bob@example.com" }),
		vnow, "bad_signature")
	moved := blockerEdit(func(vb *vectorBlocker) { vb.ID = "blk_VECTOR2" })
	add("moved: the answer to another blocker with the same content", moved, good.Wire(), vnow, "other_blocker")
	add("moved: the token rewritten to name the other blocker", moved, edit(good, func(a *Answer) {
		a.BlockerID, a.Fingerprint = moved.ID, FingerprintOf(moved.blocker(t))
	}), vnow, "bad_signature")
	add("moved: the same blocker id in another customer", blockerEdit(func(vb *vectorBlocker) { vb.Customer = "globex" }),
		good.Wire(), vnow, "other_blocker")
	changedText := blockerEdit(func(vb *vectorBlocker) { vb.Evidence[0].Text = "411 of 412 tests pass" })
	add("changed evidence: another text", changedText, good.Wire(), vnow, "changed_blocker")
	add("changed evidence: another time", blockerEdit(func(vb *vectorBlocker) {
		vb.Evidence[0].SeenAt = "2026-12-18T09:00:00.12345679+01:00"
	}), good.Wire(), vnow, "changed_blocker")
	add("changed evidence: an item added", blockerEdit(func(vb *vectorBlocker) {
		vb.Evidence = append(vb.Evidence, vectorEvidence{SeenAt: "2026-12-18T09:40:00Z", Text: "a new failure"})
	}), good.Wire(), vnow, "changed_blocker")
	add("changed evidence: the token's fingerprint rewritten to match", changedText, edit(good, func(a *Answer) {
		a.Fingerprint = FingerprintOf(changedText.blocker(t))
	}), vnow, "bad_signature")
	add("time: checked at the expiry", base, good.Wire(), formatTime(good.ExpiresAt), "expired")
	add("time: checked a second before the expiry", base, good.Wire(),
		formatTime(good.ExpiresAt.Add(-time.Second)), "ok")
	add("time: checked well before it was given", base, good.Wire(),
		formatTime(testNow.Add(-MaxClockSkew-time.Second)), "not_yet_valid")
	add("level: signed for an answerer who may answer only up to B", base,
		resign(s, func() Answer { a := good; a.By.MaxLevel = blocker.LevelB; return a }()).Wire(), vnow, "not_allowed")
	asAgent := func(level string, upTo blocker.Level) (vectorBlocker, Wire) {
		vb := blockerEdit(func(vb *vectorBlocker) { vb.Level = level })
		a := good
		a.Level, a.Fingerprint = vb.blocker(t).Level, FingerprintOf(vb.blocker(t))
		a.By = Answerer{Kind: ManagerAgent, Name: "release-manager", Issuer: "https://auth.example.com",
			Subject: "client-release-manager", MaxLevel: upTo}
		a.SignIn.Method = AgentToken
		return vb, resign(s, a).Wire()
	}
	agentD, agentDWire := asAgent("D", blocker.LevelD)
	add("level: signed for a manager agent at level D, which only a person may answer", agentD, agentDWire,
		vnow, "not_allowed")
	agentB, agentBWire := asAgent("B", blocker.LevelC)
	add("level: signed for a manager agent delegated C at level B, which only a person may answer in phase 1",
		agentB, agentBWire, vnow, "not_allowed")
	add("invalid: signed for a manager agent that signed in with OpenID Connect", base,
		resign(s, func() Answer {
			a := good
			a.By.Kind, a.By.MaxLevel = ManagerAgent, blocker.LevelC
			return a
		}()).Wire(), vnow, "invalid")
	add("malformed: the token padded", base, func() Wire { w := good.Wire(); w.Signature += "=="; return w }(),
		vnow, "malformed")
	add("malformed: a line break in the token", base, func() Wire {
		w := good.Wire()
		w.Signature = w.Signature[:40] + "\n" + w.Signature[40:]
		return w
	}(), vnow, "malformed")
	add("malformed: a time with a fraction", base,
		func() Wire { w := good.Wire(); w.AnsweredAt = "2026-12-18T10:00:00.0Z"; return w }(), vnow, "malformed")

	key := func(sg *Signer, name string) vectorKey {
		seed := sha256Seed(name)
		return vectorKey{
			ID: sg.KeyID(), PublicKey: base64.StdEncoding.EncodeToString(sg.PublicKey().Key),
			TestSeed: hex.EncodeToString(seed[:]),
		}
	}
	v := vectors{
		Comment: "Test vectors for signed answers (SPEC.md). TEST KEYS ONLY: their seeds are public, " +
			"so nothing may trust them. Each case: build the blocker as the agent knows it, parse the " +
			"answer, check it at the time now with only trusted_keys trusted, and get want.",
		TrustedKeys:   []vectorKey{key(s, "test key 1")},
		UntrustedKeys: []vectorKey{key(other, "test key 2")},
		Debug: vectorDebug{
			Case:             cases[0].Name,
			FingerprintInput: hex.EncodeToString(fingerprintInput(b)),
			SignedBytes:      hex.EncodeToString(good.signedBytes()),
			TokenPayload:     hex.EncodeToString(tokenFields(good)),
		},
		Cases: cases,
	}
	for _, r := range results {
		v.Results = append(v.Results, vectorLabel{Want: r.want, Meaning: r.meaning})
	}
	return v
}

// The vectors file is what this package makes today. Run with -update to
// rewrite it after a deliberate change; a change to it is a change to the
// format every client implements.
func TestVectorsFileIsCurrent(t *testing.T) {
	data, err := json.MarshalIndent(buildVectors(t), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.FromSlash(vectorsFile)
	if *update {
		if err := os.WriteFile(path, data, 0o644); err != nil { //nolint:gosec // test data, public
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("%s is not what the package makes; run go test ./internal/blocker/answer -run TestVectorsFileIsCurrent -update", vectorsFile)
	}
}

// Each case in the file gives its want when read as a client would: from
// the JSON alone, with only the trusted keys.
func TestVectorsGiveTheirResult(t *testing.T) {
	data, err := os.ReadFile(filepath.FromSlash(vectorsFile))
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	var pubs []PublicKey
	for _, k := range v.TrustedKeys {
		raw, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		pubs = append(pubs, PublicKey{ID: k.ID, Key: ed25519.PublicKey(raw)})
	}
	keys, err := NewKeys(pubs...)
	if err != nil {
		t.Fatal(err)
	}
	wants := map[string]bool{}
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			b := c.Blocker.blocker(t)
			if got := FingerprintOf(b).String(); got != c.Fingerprint {
				t.Errorf("fingerprint %s, the file says %s", got, c.Fingerprint)
			}
			now, err := parseTime(c.Now)
			if err != nil {
				t.Fatal(err)
			}
			a, err := ParseWire(c.Answer)
			if err == nil {
				err = Verify(a, b, now, keys)
			}
			if got := wantOf(err); got != c.Want {
				t.Errorf("got %s (%v), want %s", got, err, c.Want)
			}
			wants[c.Want] = true
		})
	}
	for _, r := range results {
		if !wants[r.want] {
			t.Errorf("no case gives %s", r.want)
		}
	}
	if !strings.Contains(v.Comment, "TEST KEYS ONLY") {
		t.Error("the file does not mark its keys as test keys")
	}
}
