package answer

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The key set a broker publishes is its public keys, by id; a client that
// parses it trusts them, and Verify accepts the answers they signed.
func TestKeySetRoundTrip(t *testing.T) {
	one, two := testSigner(t), otherSigner(t)
	doc, err := MarshalKeySet(one.PublicKey(), two.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(doc, &raw); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"key_id": one.KeyID(), "alg": "Ed25519",
		"public_key": base64.RawURLEncoding.EncodeToString(one.PublicKey().Key),
	}
	if len(raw.Keys) != 2 || len(raw.Keys[0]) != len(want) || raw.Keys[0]["key_id"] != want["key_id"] ||
		raw.Keys[0]["alg"] != want["alg"] || raw.Keys[0]["public_key"] != want["public_key"] ||
		raw.Keys[1]["key_id"] != two.KeyID() {
		t.Errorf("the key set is %s", doc)
	}

	keys, err := ParseKeySet(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Signer{one, two} {
		if pub, ok := keys.lookup(s.KeyID()); !ok || !pub.Equal(s.PublicKey().Key) {
			t.Errorf("the parsed set does not trust %s", s.KeyID())
		}
	}
	a := mustSign(t, one, testRequest(), testNow)
	if err := Verify(a, testBlocker(), testNow, keys); err != nil {
		t.Errorf("Verify with the published keys: %v", err)
	}
}

// A client refuses a key set that is not exactly the published form, or
// that pairs a key with an id that is not its own.
func TestParseKeySetRefuses(t *testing.T) {
	one, two := testSigner(t), otherSigner(t)
	key := base64.RawURLEncoding.EncodeToString(one.PublicKey().Key)
	entry := func(id, alg, pub string) string {
		return `{"key_id":"` + id + `","alg":"` + alg + `","public_key":"` + pub + `"}`
	}
	set := func(entries ...string) string { return `{"keys":[` + strings.Join(entries, ",") + `]}` }
	many := make([]string, MaxPublishedKeys+1)
	for i := range many {
		many[i] = entry(one.KeyID(), "Ed25519", key)
	}
	tests := map[string]string{
		"not JSON":                "{",
		"no keys":                 `{"keys":[]}`,
		"keys missing":            `{}`,
		"an unknown field":        `{"keys":[` + entry(one.KeyID(), "Ed25519", key) + `],"x":1}`,
		"an unknown key field":    set(`{"key_id":"` + one.KeyID() + `","alg":"Ed25519","public_key":"` + key + `","use":"sig"}`),
		"another algorithm":       set(entry(one.KeyID(), "ES256", key)),
		"another key's id":        set(entry(two.KeyID(), "Ed25519", key)),
		"padding":                 set(entry(one.KeyID(), "Ed25519", key+"=")),
		"standard base64":         set(entry(one.KeyID(), "Ed25519", strings.NewReplacer("-", "+", "_", "/").Replace(key)+"+")),
		"a short key":             set(entry(one.KeyID(), "Ed25519", key[:40])),
		"a line break in the key": set(entry(one.KeyID(), "Ed25519", key[:10]+`\n`+key[10:])),
		"the same id twice":       set(entry(one.KeyID(), "Ed25519", key), entry(one.KeyID(), "Ed25519", key)),
		"too many keys":           set(many...),
		"trailing data":           set(entry(one.KeyID(), "Ed25519", key)) + "{}",
		"over the size limit":     set(entry(one.KeyID(), "Ed25519", key)) + strings.Repeat(" ", MaxKeySetSize),
		"keys that is not a list": `{"keys":{}}`,
	}
	for name, doc := range tests {
		t.Run(name, func(t *testing.T) {
			if keys, err := ParseKeySet([]byte(doc)); !errors.Is(err, ErrInvalid) {
				t.Errorf("ParseKeySet = %v, %v; want ErrInvalid", keys, err)
			}
		})
	}
	if _, err := MarshalKeySet(); !errors.Is(err, ErrInvalid) {
		t.Errorf("MarshalKeySet() = %v, want ErrInvalid for no keys", err)
	}
}
