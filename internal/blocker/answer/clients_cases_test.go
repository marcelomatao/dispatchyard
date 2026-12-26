package answer

import (
	"crypto/ed25519"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// moreClientCases are the fixtures' cases beyond the vectors: every level
// limit, the blocker's copy, the trusted keys, and more of the
// answer's rules and form.
func moreClientCases(t *testing.T, v vectors) []clientCase {
	t.Helper()
	s := testSigner(t)
	base := v.Cases[0]
	good, err := ParseWire(base.Answer)
	if err != nil {
		t.Fatal(err)
	}
	trusted := publicOf(v.TrustedKeys...)
	var cases []clientCase
	add := func(name string, vb vectorBlocker, w Wire, now, verdict string) {
		cases = append(cases, clientCase{
			Name: name, From: "clients", BlockerID: vb.ID,
			Blocker: vb.wire(FingerprintOf(vb.blocker(t)).String()), Answer: w,
			TrustedKeys: trusted, Now: now, Verdict: verdict,
		})
	}
	atLevel := func(level string) vectorBlocker {
		vb := base.Blocker
		vb.Level = level
		return vb
	}
	// signedAs is the good answer re-signed for by at a blocker of level,
	// as a broker with a bug, or a thief of its key, would sign it.
	signedAs := func(level string, by Answerer, method Method) Wire {
		vb := atLevel(level)
		a := good
		a.Level, a.Fingerprint, a.By, a.SignIn.Method = vb.blocker(t).Level, FingerprintOf(vb.blocker(t)), by, method
		return resign(s, a).Wire()
	}
	agent := func(upTo blocker.Level) Answerer {
		return Answerer{Kind: ManagerAgent, Name: "release-manager", Issuer: "https://auth.example.com",
			Subject: "client-release-manager", MaxLevel: upTo}
	}
	operator := func(upTo role.Level) Answerer {
		return PersonAnswerer(role.NewIdentity("op@example.com", upTo, role.Operator), "https://id.example.com", "user-7")
	}
	limit := func(name, level string, by Answerer, method Method, verdict string) {
		add("level limit: "+name, atLevel(level), signedAs(level, by, method), base.Now, verdict)
	}
	limit("a manager agent delegated C, at C", "C", agent(blocker.LevelC), AgentToken, "accept")
	limit("a manager agent delegated C, at D", "D", agent(blocker.LevelC), AgentToken, "not_allowed")
	limit("a manager agent claiming D, at C", "C", agent(blocker.LevelD), AgentToken, "not_allowed")
	limit("a manager agent claiming B, at B", "B", agent(blocker.LevelB), AgentToken, "not_allowed")
	limit("a manager agent delegated C, at A", "A", agent(blocker.LevelC), AgentToken, "not_allowed")
	limit("a manager agent claiming A, at A", "A", agent(blocker.LevelA), AgentToken, "not_allowed")
	limit("a person up to D, at A", "A", operator(role.LevelD), OIDC, "accept")
	limit("a person up to D, at B", "B", operator(role.LevelD), OIDC, "accept")
	limit("a person up to C, at D", "D", operator(role.LevelC), OIDC, "not_allowed")
	limit("a person up to A, at B", "B", operator(role.LevelA), OIDC, "not_allowed")
	rule := func(upTo blocker.Level) Answerer {
		return Answerer{Kind: Rule, Name: "rule rul_1, version 2", Issuer: BrokerIssuer, Subject: "rul_1/2", MaxLevel: upTo}
	}
	model := func(upTo blocker.Level) Answerer {
		return Answerer{Kind: Judgment, Name: "judgment agent", Issuer: BrokerIssuer, Subject: "small-model-1", MaxLevel: upTo}
	}
	limit("a rule, at A", "A", rule(blocker.LevelA), ConfirmedRule, "accept")
	limit("a rule, at B", "B", rule(blocker.LevelA), ConfirmedRule, "not_allowed")
	limit("a rule claiming B, at A", "A", rule(blocker.LevelB), ConfirmedRule, "not_allowed")
	limit("a rule claiming B, at B", "B", rule(blocker.LevelB), ConfirmedRule, "not_allowed")
	limit("a rule claiming D, at D", "D", rule(blocker.LevelD), ConfirmedRule, "not_allowed")
	limit("the judgment agent, at A", "A", model(blocker.LevelB), CheckedProposal, "accept")
	limit("the judgment agent, at B", "B", model(blocker.LevelB), CheckedProposal, "accept")
	limit("the judgment agent held to A, at B", "B", model(blocker.LevelA), CheckedProposal, "not_allowed")
	limit("the judgment agent, at C", "C", model(blocker.LevelB), CheckedProposal, "not_allowed")
	limit("the judgment agent claiming C, at C", "C", model(blocker.LevelC), CheckedProposal, "not_allowed")
	limit("the judgment agent claiming D, at A", "A", model(blocker.LevelD), CheckedProposal, "not_allowed")
	limit("an admin holds no level to answer at, so its token names none", "C",
		PersonAnswerer(role.NewIdentity("root@example.com", 0, role.Admin), "https://id.example.com", "user-root"),
		OIDC, "malformed")
	limit("an admin who is also an operator up to D still answers nothing", "D",
		PersonAnswerer(role.NewIdentity("root@example.com", role.LevelD, role.Admin, role.Operator),
			"https://id.example.com", "user-root"), OIDC, "malformed")
	add("level limit: a token whose answerer kind is admin", base.Blocker,
		func() Wire { w := good.Wire(); w.Signature = rawToken(good, "admin"); return w }(), base.Now, "malformed")
	add("level limit: signed at level D for a level C blocker", base.Blocker, func() Wire {
		a := good
		a.Level = blocker.LevelD
		return resign(s, a).Wire()
	}(), base.Now, "not_allowed")

	copyOf := func(change func(*BlockerWire)) clientCase {
		c := clientCase{
			From: "clients", BlockerID: base.Blocker.ID, Blocker: base.Blocker.wire(base.Fingerprint),
			Answer: base.Answer, TrustedKeys: trusted, Now: base.Now,
		}
		change(&c.Blocker)
		return c
	}
	for _, c := range []struct {
		name, verdict string
		change        func(*BlockerWire)
	}{
		{"its fingerprint is not that of its content", "changed_blocker",
			func(w *BlockerWire) { w.Question = "Deploy to production?" }},
		{"its fingerprint is in upper case", "malformed",
			func(w *BlockerWire) { w.Fingerprint = strings.ToUpper(w.Fingerprint) }},
		{"its level is not A to D", "malformed", func(w *BlockerWire) { w.Level = "E" }},
		{"its question is empty", "malformed", func(w *BlockerWire) { w.Question = "" }},
		{"its evidence time is not RFC 3339", "malformed",
			func(w *BlockerWire) { w.Evidence[0].SeenAt = "18/12/2026 09:00" }},
	} {
		cc := copyOf(c.change)
		cc.Name, cc.Verdict = "blocker copy: "+c.name, c.verdict
		cases = append(cases, cc)
	}

	keys := func(name string, ks []trustedKey, verdict string) {
		c := clientCase{
			Name: "trusted keys: " + name, From: "clients", BlockerID: base.Blocker.ID,
			Blocker: base.Blocker.wire(base.Fingerprint), Answer: base.Answer,
			TrustedKeys: ks, Now: base.Now, Verdict: verdict,
		}
		cases = append(cases, c)
	}
	keys("none", []trustedKey{}, "unknown_key")
	keys("only another key", publicOf(v.UntrustedKeys...), "unknown_key")
	keys("the signing key and another", publicOf(append(v.UntrustedKeys, v.TrustedKeys...)...), "accept")

	resigned := func(change func(*Answer)) Wire {
		a := good
		change(&a)
		return resign(s, a).Wire()
	}
	add("time: checked exactly a minute before it was given", base.Blocker, base.Answer,
		formatTime(good.AnsweredAt.Add(-MaxClockSkew)), "accept")
	add("invalid: holds for eight days", base.Blocker,
		resigned(func(a *Answer) { a.ExpiresAt = a.AnsweredAt.Add(8 * 24 * time.Hour) }), base.Now, "invalid")
	add("invalid: expires when it is given", base.Blocker,
		resigned(func(a *Answer) { a.ExpiresAt = a.AnsweredAt }), base.Now, "invalid")
	add("invalid: signed in two minutes after answering", base.Blocker,
		resigned(func(a *Answer) { a.SignIn.At = a.AnsweredAt.Add(2 * time.Minute) }), base.Now, "invalid")
	add("invalid: an option the blocker does not offer", base.Blocker,
		resigned(func(a *Answer) { a.Option = "rollback" }), base.Now, "invalid")
	add("invalid: a manager agent signed in on the local socket", base.Blocker, resigned(func(a *Answer) {
		a.By, a.SignIn.Method = agent(blocker.LevelC), LocalSocket
	}), base.Now, "invalid")
	add("invalid: a rule that signed in as a person does", atLevel("A"),
		signedAs("A", rule(blocker.LevelA), OIDC), base.Now, "invalid")
	add("invalid: a person signed in as a confirmed rule", atLevel("A"),
		signedAs("A", operator(role.LevelD), ConfirmedRule), base.Now, "invalid")
	add("invalid: the judgment agent signed in as a confirmed rule", atLevel("A"),
		signedAs("A", model(blocker.LevelB), ConfirmedRule), base.Now, "invalid")

	wire := func(change func(*Wire)) Wire {
		w := good.Wire()
		change(&w)
		return w
	}
	payload := func() []byte {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good.Wire().Signature, tokenPrefix))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, c := range []struct {
		name   string
		change func(*Wire)
	}{
		{"neither an option nor a text", func(w *Wire) { w.Option, w.Text = "", "" }},
		{"a level in lower case", func(w *Wire) { w.Level = "c" }},
		{"a time with an offset", func(w *Wire) { w.ExpiresAt = "2026-12-19T11:00:00+01:00" }},
		{"another token version", func(w *Wire) { w.Signature = "dya2." + strings.TrimPrefix(w.Signature, tokenPrefix) }},
		{"a token in standard base64", func(w *Wire) {
			w.Signature = tokenPrefix + base64.RawStdEncoding.EncodeToString(payload())
		}},
		{"a token with a byte after its fields", func(w *Wire) {
			w.Signature = tokenPrefix + base64.RawURLEncoding.EncodeToString(append(payload(), 0))
		}},
		{"a token cut short", func(w *Wire) {
			p := payload()
			w.Signature = tokenPrefix + base64.RawURLEncoding.EncodeToString(p[:len(p)-1])
		}},
		{"a token over 4096 characters", func(w *Wire) { w.Signature += strings.Repeat("A", MaxTokenLen) }},
	} {
		add("malformed: "+c.name, base.Blocker, wire(c.change), base.Now, "malformed")
	}
	add("malformed: a key id in upper case", base.Blocker, func() Wire {
		a := good
		a.KeyID = strings.ToUpper(a.KeyID[:3]) + a.KeyID[3:]
		return a.Wire()
	}(), base.Now, "malformed")
	add("malformed: a signature of 63 bytes", base.Blocker, func() Wire {
		a := good
		a.Signature = a.Signature[:ed25519.SignatureSize-1]
		return a.Wire()
	}(), base.Now, "malformed")
	return cases
}

// rawToken returns a's token with kind written as the answerer's kind.
func rawToken(a Answer, kind string) string {
	var out []byte
	for _, s := range []string{
		a.KeyID, a.BlockerID, string(a.Customer), string(a.Fingerprint[:]), kind, a.By.Issuer, a.By.Subject,
		a.By.MaxLevel.String(), a.SignIn.Method.String(), formatTime(a.SignIn.At), string(a.Signature),
	} {
		out = appendStr(out, s)
	}
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(out)
}

// raisedBase is what an agent raised in the raised cases, with a secret the
// broker masks.
func raisedBase() raisedInput {
	return raisedInput{
		Question: "Run the migration with password=hunter2-correct-horse on staging?",
		Options:  []string{"run it", "wait"},
		HoldsUp:  "the 2.3 release",
		Evidence: []vectorEvidence{
			{SeenAt: "2026-12-18T09:00:00.123456789+01:00", Text: "the dry run passed", Source: "ci run 88"},
			{SeenAt: "2026-12-18T08:30:00Z", Text: "staging is idle"},
		},
		Level: "C",
	}
}

// recorded returns r as the broker records it: masked, unless keep, with
// blocker id and customer.
func (r raisedInput) recorded(t *testing.T, keep bool) blocker.Blocker {
	t.Helper()
	m := mask.Mask
	if keep {
		m = func(s string) string { return s }
	}
	vb := vectorBlocker{ID: "blk_RAISED1", Customer: "acme", Level: r.Level, Question: m(r.Question), HoldsUp: m(r.HoldsUp)}
	for _, o := range r.Options {
		vb.Options = append(vb.Options, m(o))
	}
	for _, ev := range r.Evidence {
		vb.Evidence = append(vb.Evidence, vectorEvidence{SeenAt: ev.SeenAt, Text: m(ev.Text), Source: m(ev.Source)})
	}
	return vb.blocker(t)
}

// raisedCases are copies of a blocker checked against what the agent
// raised.
func raisedCases(t *testing.T) []raisedCase {
	t.Helper()
	var cases []raisedCase
	add := func(name string, r raisedInput, b blocker.Blocker, verdict string) {
		cases = append(cases, raisedCase{Name: name, Raised: r, BlockerID: b.ID, Blocker: BlockerWireOf(b), Verdict: verdict})
	}
	r := raisedBase()
	changed := func(change func(*blocker.Blocker)) blocker.Blocker {
		b := r.recorded(t, false)
		b.Options = slices.Clone(b.Options)
		b.Evidence = slices.Clone(b.Evidence)
		change(&b)
		return b
	}
	add("the secret masked, times in UTC", r, r.recorded(t, false), "accept")
	add("nothing masked", r, r.recorded(t, true), "accept")
	plain := r
	plain.Question = "Run the migration on staging?"
	add("no secret to mask", plain, plain.recorded(t, false), "accept")
	add("a marker where the agent wrote nothing", plain, func() blocker.Blocker {
		b := plain.recorded(t, false)
		b.Question += " [masked:password]"
		return b
	}(), "changed_blocker")
	for _, c := range []struct {
		name   string
		change func(*blocker.Blocker)
	}{
		{"the question reworded around the marker", func(b *blocker.Blocker) {
			b.Question = strings.Replace(b.Question, "staging", "production", 1)
		}},
		{"what it holds up changed", func(b *blocker.Blocker) { b.HoldsUp = "the 2.4 release" }},
		{"an option dropped", func(b *blocker.Blocker) { b.Options = b.Options[:1] }},
		{"the options in another order", func(b *blocker.Blocker) { slices.Reverse(b.Options) }},
		{"another level", func(b *blocker.Blocker) { b.Level = blocker.LevelD }},
		{"an evidence time a nanosecond later", func(b *blocker.Blocker) {
			b.Evidence[0].SeenAt = b.Evidence[0].SeenAt.Add(time.Nanosecond)
		}},
		{"an evidence source left out", func(b *blocker.Blocker) { b.Evidence[0].Source = "" }},
		{"an evidence item dropped", func(b *blocker.Blocker) { b.Evidence = b.Evidence[:1] }},
	} {
		add(c.name, r, changed(c.change), "changed_blocker")
	}
	return cases
}

// keyCases are keys a client is told to trust.
func keyCases(t *testing.T, v vectors) []keyCase {
	t.Helper()
	k, otherK := publicOf(v.TrustedKeys...)[0], publicOf(v.UntrustedKeys...)[0]
	raw, err := base64.StdEncoding.DecodeString(k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	short := ed25519.PublicKey(raw[:31])
	return []keyCase{
		{Name: "the key under its own id", Key: k, Verdict: "accept"},
		{Name: "the key under another key's id", Key: trustedKey{ID: otherK.ID, PublicKey: k.PublicKey}, Verdict: "refused"},
		{Name: "the id in upper case", Key: trustedKey{ID: strings.ToUpper(k.ID), PublicKey: k.PublicKey}, Verdict: "refused"},
		{Name: "a key of 31 bytes under its id", Key: trustedKey{
			ID: KeyIDOf(short), PublicKey: base64.StdEncoding.EncodeToString(short),
		}, Verdict: "refused"},
		{Name: "a key that is not base64", Key: trustedKey{ID: k.ID, PublicKey: "not base64!"}, Verdict: "refused"},
	}
}

// sameAsRaised reports whether b's content is r's, each text either as the
// agent wrote it or masked as the broker masks it.
func sameAsRaised(t *testing.T, r raisedInput, b blocker.Blocker) bool {
	t.Helper()
	same := func(raised, got string) bool { return got == raised || got == mask.Mask(raised) }
	if b.Level.String() != r.Level || !same(r.Question, b.Question) || !same(r.HoldsUp, b.HoldsUp) ||
		len(b.Options) != len(r.Options) || len(b.Evidence) != len(r.Evidence) {
		return false
	}
	for i, o := range r.Options {
		if !same(o, b.Options[i]) {
			return false
		}
	}
	for i, ev := range r.Evidence {
		seen, err := time.Parse(time.RFC3339Nano, ev.SeenAt)
		if err != nil {
			t.Fatal(err)
		}
		got := b.Evidence[i]
		if !got.SeenAt.Equal(seen) || !same(ev.Text, got.Text) || !same(ev.Source, got.Source) {
			return false
		}
	}
	return true
}

// Each raised case's copy is consistent, and is what the broker records
// from what was raised exactly when the case accepts it.
func TestClientFixturesRaisedCasesAgreeWithMasking(t *testing.T) {
	for _, c := range readClientFixtures(t).RaisedCases {
		t.Run(c.Name, func(t *testing.T) {
			b, err := ParseBlockerWire(c.BlockerID, c.Blocker)
			if err != nil {
				t.Fatalf("the copy: %v", err)
			}
			if got := sameAsRaised(t, c.Raised, b); got != (c.Verdict == "accept") {
				t.Errorf("the copy is what was raised: %t, the fixture says %s", got, c.Verdict)
			}
		})
	}
}

// The masked case's copy holds a marker, so a client meets one.
func TestClientFixturesRaisedCasesHoldAMarker(t *testing.T) {
	c := readClientFixtures(t).RaisedCases[0]
	if !strings.Contains(c.Blocker.Question, "[masked:") || strings.Contains(c.Blocker.Question, "hunter2") {
		t.Errorf("the first raised case's question is not masked: %q", c.Blocker.Question)
	}
}

// NewKeys gives each key case its verdict.
func TestClientFixturesKeyCasesAgreeWithNewKeys(t *testing.T) {
	for _, c := range readClientFixtures(t).KeyCases {
		t.Run(c.Name, func(t *testing.T) {
			got := "accept"
			if _, err := keysOf([]trustedKey{c.Key}); err != nil {
				got = "refused"
			}
			if got != c.Verdict {
				t.Errorf("NewKeys gives %s, the fixture says %s", got, c.Verdict)
			}
		})
	}
}
