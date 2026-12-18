package answer

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// testRequest answers testBlocker as a person signed in with OpenID Connect
// ten minutes before now.
func testRequest() Request {
	return Request{
		Blocker: testBlocker(),
		Option:  "yes",
		Text:    "go ahead",
		By: PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: SignIn{Method: OIDC, At: testNow.Add(-10 * time.Minute)},
	}
}

func mustSign(t *testing.T, s *Signer, req Request, now time.Time) Answer {
	t.Helper()
	a, err := s.Sign(req, now)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSignRecordsTheAnswer(t *testing.T) {
	s := testSigner(t)
	now := testNow.Add(1500 * time.Millisecond)
	a := mustSign(t, s, testRequest(), now)
	want := Answer{
		BlockerID: "blk_1", Customer: "acme", Fingerprint: FingerprintOf(testBlocker()),
		Level: blocker.LevelC, Option: "yes", Text: "go ahead",
		By: Answerer{
			Kind: Person, Name: "ana@example.com", Issuer: "https://id.example.com",
			Subject: "user-123", MaxLevel: blocker.LevelD,
		},
		SignIn:     SignIn{Method: OIDC, At: testNow.Add(-10 * time.Minute)},
		AnsweredAt: testNow.Add(time.Second), ExpiresAt: testNow.Add(time.Second + DefaultTTL),
		KeyID: s.KeyID(),
	}
	got := a
	got.Signature = nil
	if !equalAnswers(got, want) {
		t.Errorf("Sign =\n%+v\nwant\n%+v", got, want)
	}
	if !ed25519.Verify(s.PublicKey().Key, a.signedBytes(), a.Signature) {
		t.Error("the signature does not verify over the signed bytes")
	}
}

func TestSignMasksTheText(t *testing.T) {
	req := testRequest()
	req.Text = "use password=hunter2-correct-horse to log in"
	a := mustSign(t, testSigner(t), req, testNow)
	if strings.Contains(a.Text, "hunter2") {
		t.Errorf("the signed text holds the secret: %q", a.Text)
	}
}

func TestSignTakesTheTTL(t *testing.T) {
	req := testRequest()
	req.TTL = time.Hour + 500*time.Millisecond
	a := mustSign(t, testSigner(t), req, testNow)
	if want := testNow.Add(time.Hour); !a.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", a.ExpiresAt, want)
	}
}

// The signature covers exactly the bytes SPEC.md describes, written out here
// a second way.
func TestSignedBytesFollowTheSpec(t *testing.T) {
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	var buf bytes.Buffer
	str := func(s string) {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(s)))
		buf.WriteString(s)
	}
	fp := FingerprintOf(testBlocker())
	for _, s := range []string{
		"dispatchyard answer signature v1", a.KeyID, "blk_1", "acme", string(fp[:]), "C",
		"yes", "go ahead", "ana@example.com", "person", "https://id.example.com", "user-123", "D",
		"oidc", "2026-12-18T09:50:00Z", "2026-12-18T10:00:00Z", "2026-12-19T10:00:00Z",
	} {
		str(s)
	}
	if got := a.signedBytes(); !bytes.Equal(got, buf.Bytes()) {
		t.Errorf("signed bytes\n got %q\nwant %q", got, buf.Bytes())
	}
}

func TestSignRefuses(t *testing.T) {
	tests := map[string]func(*Request){
		"no blocker id":            func(r *Request) { r.Blocker.ID = "" },
		"no customer":              func(r *Request) { r.Blocker.Customer = "" },
		"blocker with no level":    func(r *Request) { r.Blocker.Level = 0 },
		"neither option nor text":  func(r *Request) { r.Option, r.Text = "", "" },
		"option not offered":       func(r *Request) { r.Option = "maybe" },
		"option with none offered": func(r *Request) { r.Blocker.Options = nil },
		"option too long": func(r *Request) {
			r.Blocker.Options[0] = strings.Repeat("o", blocker.MaxOptionLen+1)
			r.Option = r.Blocker.Options[0]
		},
		"text too long":       func(r *Request) { r.Text = strings.Repeat("é", MaxTextLen+1) },
		"text not UTF-8":      func(r *Request) { r.Text = "\xff" },
		"no name":             func(r *Request) { r.By.Name = "" },
		"name too long":       func(r *Request) { r.By.Name = strings.Repeat("n", MaxNameLen+1) },
		"name too many bytes": func(r *Request) { r.By.Name = strings.Repeat("😀", MaxNameLen) },
		"no issuer":           func(r *Request) { r.By.Issuer = "" },
		"issuer too long":     func(r *Request) { r.By.Issuer = strings.Repeat("i", MaxIssuerSize+1) },
		"no subject":          func(r *Request) { r.By.Subject = "" },
		"subject too long":    func(r *Request) { r.By.Subject = strings.Repeat("s", MaxSubjectSize+1) },
		"no kind":             func(r *Request) { r.By.Kind = 0 },
		"no sign-in method":   func(r *Request) { r.SignIn.Method = 0 },
		"person with an agent token": func(r *Request) {
			r.SignIn.Method = AgentToken
		},
		"agent with OpenID Connect": func(r *Request) {
			r.By.Kind = ManagerAgent
		},
		"agent on the local socket": func(r *Request) {
			r.By.Kind, r.SignIn.Method = ManagerAgent, LocalSocket
		},
		"no sign-in time":        func(r *Request) { r.SignIn.At = time.Time{} },
		"sign-in in the future":  func(r *Request) { r.SignIn.At = testNow.Add(MaxClockSkew + time.Second) },
		"negative time to live":  func(r *Request) { r.TTL = -time.Hour },
		"time to live too long":  func(r *Request) { r.TTL = MaxTTL + time.Second },
		"time to live under 1 s": func(r *Request) { r.TTL = time.Millisecond },
	}
	s := testSigner(t)
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			req := testRequest()
			change(&req)
			if _, err := s.Sign(req, testNow); !errors.Is(err, ErrInvalid) {
				t.Errorf("Sign: %v, want ErrInvalid", err)
			}
		})
	}
}

// Who may answer is role.MayAnswer's decision, for people and for manager
// agents within the level delegated to them.
func TestSignRefusesAnAnswererAboveTheirLevel(t *testing.T) {
	tests := []struct {
		name string
		by   Answerer
		via  Method
		want error
	}{
		{"operator up to D", PersonAnswerer(role.NewIdentity("a", role.LevelD, role.Operator), "i", "s"), OIDC, nil},
		{"operator up to C", PersonAnswerer(role.NewIdentity("a", role.LevelC, role.Operator), "i", "s"), OIDC, nil},
		{"operator up to B", PersonAnswerer(role.NewIdentity("a", role.LevelB, role.Operator), "i", "s"), OIDC, ErrNotAllowed},
		{"local owner", PersonAnswerer(role.LocalOwner("uid=1000"), "local", "1000"), LocalSocket, nil},
		{"admin and operator", PersonAnswerer(role.NewIdentity("a", role.LevelD, role.Admin, role.Operator), "i", "s"), OIDC, ErrNotAllowed},
		{"viewer", PersonAnswerer(role.NewIdentity("a", 0, role.Viewer), "i", "s"), OIDC, ErrNotAllowed},
		{"agent delegated C", Answerer{Kind: ManagerAgent, Name: "mgr", Issuer: "i", Subject: "c", MaxLevel: blocker.LevelC}, AgentToken, nil},
		{"agent delegated B", Answerer{Kind: ManagerAgent, Name: "mgr", Issuer: "i", Subject: "c", MaxLevel: blocker.LevelB}, AgentToken, ErrNotAllowed},
	}
	s := testSigner(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := testRequest()
			req.By, req.SignIn.Method = tc.by, tc.via
			_, err := s.Sign(req, testNow)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("Sign: %v, want %v", err, tc.want)
			}
		})
	}
}

func equalAnswers(a, b Answer) bool {
	return a.BlockerID == b.BlockerID && a.Customer == b.Customer && a.Fingerprint == b.Fingerprint &&
		a.Level == b.Level && a.Option == b.Option && a.Text == b.Text && a.By == b.By &&
		a.SignIn.Method == b.SignIn.Method && a.SignIn.At.Equal(b.SignIn.At) &&
		a.AnsweredAt.Equal(b.AnsweredAt) && a.ExpiresAt.Equal(b.ExpiresAt) &&
		a.KeyID == b.KeyID && bytes.Equal(a.Signature, b.Signature)
}
