package answer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

var testNow = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// testBlocker is a blocker with every field set, as Raise returns it.
func testBlocker() blocker.Blocker {
	return blocker.Blocker{
		ID: "blk_1", Customer: "acme", Agent: "builder", SessionID: "s1", Level: blocker.LevelC,
		RaisedAt: testNow.Add(-time.Hour), Deadline: testNow.Add(time.Hour),
		Question: "Deploy to staging?", Options: []string{"yes", "no"}, HoldsUp: "the release",
		Evidence: []blocker.Evidence{
			{SeenAt: testNow.Add(-2 * time.Hour).Add(123456789), Text: "tests pass", Source: "ci"},
			{SeenAt: testNow.Add(-90 * time.Minute), Text: "no source"},
		},
	}
}

// The fingerprint is SHA-256 over exactly the bytes SPEC.md describes,
// written out here a second way.
func TestFingerprintFollowsTheSpec(t *testing.T) {
	var buf bytes.Buffer
	str := func(s string) {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(s)))
		buf.WriteString(s)
	}
	b := testBlocker()
	str("dispatchyard blocker fingerprint v1")
	str("blk_1")
	str("acme")
	str("C")
	str("Deploy to staging?")
	str("the release")
	_ = binary.Write(&buf, binary.BigEndian, uint32(2))
	str("yes")
	str("no")
	_ = binary.Write(&buf, binary.BigEndian, uint32(2))
	_ = binary.Write(&buf, binary.BigEndian, b.Evidence[0].SeenAt.Unix())
	_ = binary.Write(&buf, binary.BigEndian, uint32(b.Evidence[0].SeenAt.Nanosecond()))
	str("tests pass")
	str("ci")
	_ = binary.Write(&buf, binary.BigEndian, b.Evidence[1].SeenAt.Unix())
	_ = binary.Write(&buf, binary.BigEndian, uint32(b.Evidence[1].SeenAt.Nanosecond()))
	str("no source")
	str("")
	if got := fingerprintInput(b); !bytes.Equal(got, buf.Bytes()) {
		t.Fatalf("fingerprint input\n got %x\nwant %x", got, buf.Bytes())
	}
	want := sha256.Sum256(buf.Bytes())
	got := FingerprintOf(b)
	if got != Fingerprint(want) {
		t.Errorf("FingerprintOf = %s, want %x", got, want)
	}
	if got.String() != hex.EncodeToString(want[:]) {
		t.Errorf("String() = %q, want lower-case hex", got.String())
	}
}

// Every field the person answering saw changes the fingerprint, and the
// fields they did not see do not.
func TestFingerprintCoversWhatTheAnswererSaw(t *testing.T) {
	base := FingerprintOf(testBlocker())
	changed := map[string]func(*blocker.Blocker){
		"id":              func(b *blocker.Blocker) { b.ID = "blk_2" },
		"customer":        func(b *blocker.Blocker) { b.Customer = "other" },
		"level":           func(b *blocker.Blocker) { b.Level = blocker.LevelD },
		"question":        func(b *blocker.Blocker) { b.Question += "!" },
		"holds up":        func(b *blocker.Blocker) { b.HoldsUp += "!" },
		"option text":     func(b *blocker.Blocker) { b.Options[1] = "maybe" },
		"option order":    func(b *blocker.Blocker) { b.Options[0], b.Options[1] = b.Options[1], b.Options[0] },
		"option added":    func(b *blocker.Blocker) { b.Options = append(b.Options, "later") },
		"no options":      func(b *blocker.Blocker) { b.Options = nil },
		"evidence text":   func(b *blocker.Blocker) { b.Evidence[0].Text = "tests fail" },
		"evidence source": func(b *blocker.Blocker) { b.Evidence[1].Source = "ci" },
		"evidence time":   func(b *blocker.Blocker) { b.Evidence[0].SeenAt = b.Evidence[0].SeenAt.Add(1) },
		"evidence order": func(b *blocker.Blocker) {
			b.Evidence[0], b.Evidence[1] = b.Evidence[1], b.Evidence[0]
		},
		"evidence dropped": func(b *blocker.Blocker) { b.Evidence = b.Evidence[:1] },
		"evidence long ago": func(b *blocker.Blocker) {
			b.Evidence[0].SeenAt = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
		},
		// Moving text across a field boundary must not give the same bytes.
		"text moved between fields": func(b *blocker.Blocker) {
			b.Question, b.HoldsUp = "Deploy to staging?the", " release"
		},
		"text moved between options": func(b *blocker.Blocker) { b.Options = []string{"yesn", "o"} },
	}
	for name, change := range changed {
		t.Run(name, func(t *testing.T) {
			b := testBlocker()
			change(&b)
			if FingerprintOf(b) == base {
				t.Error("the fingerprint did not change")
			}
		})
	}
	unseen := map[string]func(*blocker.Blocker){
		"agent":     func(b *blocker.Blocker) { b.Agent = "other" },
		"session":   func(b *blocker.Blocker) { b.SessionID = "s2" },
		"raised at": func(b *blocker.Blocker) { b.RaisedAt = b.RaisedAt.Add(time.Minute) },
		"deadline":  func(b *blocker.Blocker) { b.Deadline = time.Time{} },
		"time zone": func(b *blocker.Blocker) {
			b.Evidence[0].SeenAt = b.Evidence[0].SeenAt.In(time.FixedZone("x", 3600))
		},
	}
	for name, change := range unseen {
		t.Run(name, func(t *testing.T) {
			b := testBlocker()
			change(&b)
			if FingerprintOf(b) != base {
				t.Error("the fingerprint changed")
			}
		})
	}
}
