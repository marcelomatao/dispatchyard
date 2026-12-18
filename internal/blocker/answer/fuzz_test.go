package answer

import (
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// fuzzSigner is the broker's key in the fuzz targets, and fuzzAnswers the
// only answers it signs there.
func fuzzSigner(f *testing.F) (*Signer, *Keys, []Answer) {
	f.Helper()
	seed := sha256Seed("fuzz key")
	s, err := NewSigner(seed[:])
	if err != nil {
		f.Fatal(err)
	}
	keys, err := NewKeys(s.PublicKey())
	if err != nil {
		f.Fatal(err)
	}
	req := Request{
		Blocker: testBlocker(), Option: "yes", Text: "go ahead",
		By: PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: SignIn{Method: OIDC, At: testNow.Add(-10 * time.Minute)},
	}
	var answers []Answer
	for _, change := range []func(*Request){
		func(*Request) {},
		func(r *Request) { r.Option = "" },
		func(r *Request) { r.Text = "" },
	} {
		r := req
		change(&r)
		a, err := s.Sign(r, testNow)
		if err != nil {
			f.Fatal(err)
		}
		answers = append(answers, a)
	}
	return s, keys, answers
}

func addWire(f *testing.F, w Wire) {
	f.Add(w.Option, w.Text, w.Level, w.AnsweredBy, w.AnsweredAt, w.ExpiresAt, w.Signature)
}

// A wire answer parses only in the one form this package writes, so it
// writes back the same; and whatever its fields, it verifies only when it
// is one the broker's key signed, field for field.
func FuzzParseWire(f *testing.F) {
	_, keys, answers := fuzzSigner(f)
	for _, a := range answers {
		addWire(f, a.Wire())
	}
	w := answers[0].Wire()
	token := strings.TrimPrefix(w.Signature, tokenPrefix)
	payload, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		f.Fatal(err)
	}
	for _, change := range []func(*Wire){
		func(w *Wire) { w.Signature = "dya2." + token },
		func(w *Wire) { w.Signature = tokenPrefix + token + "=" },
		func(w *Wire) { w.Signature = tokenPrefix + base64.StdEncoding.EncodeToString(payload) },
		func(w *Wire) { w.Signature = tokenPrefix + token[:len(token)-1] },
		func(w *Wire) { w.Signature = tokenPrefix + base64.RawURLEncoding.EncodeToString(append(payload, 0)) },
		func(w *Wire) { w.Signature = tokenPrefix + strings.Repeat("A", MaxTokenLen) },
		func(w *Wire) { w.Signature = tokenPrefix + "\xff\x00" },
		func(w *Wire) { w.Level = "c" },
		func(w *Wire) { w.Level = "D" },
		func(w *Wire) { w.Option = "no" },
		func(w *Wire) { w.Text = "go ahead\u202e" },
		func(w *Wire) { w.AnsweredAt = "2026-12-18T11:00:00+01:00" },
		func(w *Wire) { w.ExpiresAt = "2026-12-18T10:00:00.000Z" },
		func(w *Wire) { w.AnsweredBy = strings.Repeat("\x00", 300) },
		func(w *Wire) { w.Option, w.Text = "", "" },
	} {
		c := w
		change(&c)
		addWire(f, c)
	}
	f.Fuzz(func(t *testing.T, option, text, level, by, answeredAt, expiresAt, signature string) {
		w := Wire{Option: option, Text: text, Level: level, AnsweredBy: by, AnsweredAt: answeredAt,
			ExpiresAt: expiresAt, Signature: signature}
		a, err := ParseWire(w)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("ParseWire refused with %v, which is not ErrMalformed", err)
			}
			return
		}
		if back := a.Wire(); back != w {
			t.Fatalf("ParseWire took a form this package does not write:\n%+v\nwrites back as\n%+v", w, back)
		}
		if err := Verify(a, testBlocker(), testNow, keys); err == nil && !signedByBroker(a, answers) {
			t.Fatalf("Verify accepted an answer the broker never signed: %+v", w)
		}
	})
}

// signedByBroker reports whether a is one of answers, field for field.
func signedByBroker(a Answer, answers []Answer) bool {
	for _, b := range answers {
		if equalAnswers(a, b) {
			return true
		}
	}
	return false
}

// A blocker in its wire form parses only when its content has the
// fingerprint it names, and writes back to the same blocker.
func FuzzParseBlockerWire(f *testing.F) {
	w := BlockerWireOf(testBlocker())
	add := func(w BlockerWire) {
		var seen, text, source string
		if len(w.Evidence) > 0 {
			seen, text, source = w.Evidence[0].SeenAt, w.Evidence[0].Text, w.Evidence[0].Source
		}
		var o1, o2 string
		if len(w.Options) == 2 {
			o1, o2 = w.Options[0], w.Options[1]
		}
		f.Add(w.Customer, w.Level, w.Question, w.HoldsUp, o1, o2, seen, text, source, w.Fingerprint)
	}
	add(w)
	one := BlockerWireOf(blocker.Blocker{ID: "blk_1", Customer: "acme", Level: blocker.LevelC,
		Question: "Deploy?", HoldsUp: "the release", Options: []string{"yes", "no"},
		Evidence: []blocker.Evidence{{SeenAt: testNow, Text: "tests pass", Source: "ci"}}})
	add(one)
	for _, change := range []func(*BlockerWire){
		func(w *BlockerWire) { w.Evidence[0].SeenAt = "2026-12-18T11:00:00+01:00" },
		func(w *BlockerWire) { w.Evidence[0].SeenAt = "0000-01-01T00:00:00+00:01" },
		func(w *BlockerWire) { w.Fingerprint = strings.ToUpper(w.Fingerprint) },
		func(w *BlockerWire) { w.Question = "bad \xff" },
		func(w *BlockerWire) { w.Level = "E" },
	} {
		c := one
		c.Evidence = append([]EvidenceWire(nil), one.Evidence...)
		change(&c)
		add(c)
	}
	f.Fuzz(func(t *testing.T, customer, level, question, holdsUp, o1, o2, seen, text, source, fp string) {
		w := BlockerWire{Customer: customer, Level: level, Question: question, HoldsUp: holdsUp,
			Fingerprint: fp}
		if o1 != "" || o2 != "" {
			w.Options = []string{o1, o2}
		}
		if seen != "" || text != "" || source != "" {
			w.Evidence = []EvidenceWire{{SeenAt: seen, Text: text, Source: source}}
		}
		b, err := ParseBlockerWire("blk_1", w)
		if err != nil {
			if !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrChangedBlocker) {
				t.Fatalf("ParseBlockerWire refused with %v, not ErrMalformed or ErrChangedBlocker", err)
			}
			return
		}
		again, err := ParseBlockerWire("blk_1", BlockerWireOf(b))
		if err != nil || !reflect.DeepEqual(BlockerWireOf(again), BlockerWireOf(b)) {
			t.Fatalf("the blocker parsed from %+v does not write back: %+v, %v", w, again, err)
		}
	})
}

// A key set document parses only in its published form.
func FuzzParseKeySet(f *testing.F) {
	s, _, _ := fuzzSigner(f)
	doc, err := MarshalKeySet(s.PublicKey())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(doc)
	f.Add([]byte(`{"keys":[]}`))
	f.Add([]byte(`{"keys":null}`))
	f.Add(append(doc, doc...))
	f.Add([]byte(`{"keys":[{"key_id":"x","alg":"Ed25519","public_key":"` + strings.Repeat("A", 43) + `"}]}`))
	f.Add([]byte(strings.Repeat("[", 10000)))
	f.Fuzz(func(t *testing.T, doc []byte) {
		keys, err := ParseKeySet(doc)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("ParseKeySet refused with %v, not ErrInvalid", err)
			}
			return
		}
		if len(keys.keys) == 0 || len(keys.keys) > MaxPublishedKeys {
			t.Fatalf("ParseKeySet returned %d keys", len(keys.keys))
		}
	})
}
