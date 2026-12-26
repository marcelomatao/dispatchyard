package stepsign

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

func newKey(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pub), priv
}

// A step runs once with a signature of one of its customer's keys; the
// same step signed again runs again.
func TestCheck(t *testing.T) {
	pub1, key1 := newKey(t)
	pub2, key2 := newKey(t)
	now := t0
	c, err := NewChecker("# acme's\nacme="+pub1+"\nacme="+pub2+"\n", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"make", "check"}
	now = now.Add(time.Second)
	first := Sign(key1, Step{"lse_1", "builder-1", argv}, now)
	if err := c.Check("acme", Step{"lse_1", "builder-1", argv}, first); err != nil {
		t.Errorf("a signed step: %v", err)
	}
	if err := c.Check("acme", Step{"lse_1", "builder-1", argv}, first); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "used already") {
		t.Errorf("the same signature again: %v", err)
	}
	if err := c.Check("acme", Step{"lse_1", "builder-1", argv}, Sign(key2, Step{"lse_1", "builder-1", argv}, now)); err != nil {
		t.Errorf("signed again, by the customer's other key: %v", err)
	}
	// Once too old to count, a signature is kept no longer.
	now = now.Add(2 * Window)
	if err := c.Check("acme", Step{"lse_2", "builder-1", argv}, Sign(key1, Step{"lse_2", "builder-1", argv}, now)); err != nil || len(c.seen) != 1 {
		t.Errorf("later: %v, with %d signatures kept, want 1", err, len(c.seen))
	}
	none, err := NewChecker(" none\n", nil)
	if err != nil || none.Check("acme", Step{"lse_1", "builder-1", argv}, Signature{}) != nil {
		t.Errorf("a runner that needs no signature: %v", err)
	}
}

func TestCheckRefuses(t *testing.T) {
	pub, key := newKey(t)
	_, other := newKey(t)
	now := t0.Add(time.Hour)
	argv := []string{"make", "check"}
	good := Sign(key, Step{"lse_1", "builder-1", argv}, now)
	moved := good
	moved.At = now.Add(time.Second)
	for name, tt := range map[string]struct {
		customer, lease string
		argv            []string
		sig             Signature
		why             string
	}{
		"no signature":        {"acme", "lse_1", argv, Signature{}, "no signature"},
		"another key":         {"acme", "lse_1", argv, Sign(other, Step{"lse_1", "builder-1", argv}, now), "no key"},
		"another customer":    {"globex", "lse_1", argv, good, "no key"},
		"another lease":       {"acme", "lse_2", argv, good, "no key"},
		"another machine":     {"acme", "lse_1", argv, good, "no key"},
		"another command":     {"acme", "lse_1", []string{"make", "deploy"}, good, "no key"},
		"words cut elsewhere": {"acme", "lse_1", []string{"make check"}, good, "no key"},
		"one word more":       {"acme", "lse_1", []string{"make", "check", ""}, good, "no key"},
		"another time":        {"acme", "lse_1", argv, moved, "no key"},
		"too old":             {"acme", "lse_1", argv, Sign(key, Step{"lse_1", "builder-1", argv}, now.Add(-Window-time.Second)), "too far"},
		"ahead":               {"acme", "lse_1", argv, Sign(key, Step{"lse_1", "builder-1", argv}, now.Add(Window+time.Second)), "too far"},
		"before the runner":   {"acme", "lse_1", argv, Sign(key, Step{"lse_1", "builder-1", argv}, now.Add(-time.Minute)), "before this runner started"},
	} {
		c, err := NewChecker("acme="+pub, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		machine := "builder-1"
		if name == "another machine" {
			machine = "builder-2"
		}
		if err := c.Check(tt.customer, Step{tt.lease, machine, tt.argv}, tt.sig); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s: %v, want ErrRefused with %q", name, err, tt.why)
		}
	}
}

func TestNewCheckerRefuses(t *testing.T) {
	pub, _ := newKey(t)
	for _, grant := range []string{"", "# none yet", pub, "=" + pub, "acme=short", "acme =" + pub, "acme=" + pub + "\nnone"} {
		if _, err := NewChecker(grant, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("NewChecker(%q) = %v, want ErrInvalid", grant, err)
		}
	}
}

// A signature's mark is its own, and a file or job may have it as its name.
func TestMark(t *testing.T) {
	_, key := newKey(t)
	a, b := Sign(key, Step{"lse_1", "builder-1", []string{"make"}}, t0), Sign(key, Step{"lse_1", "builder-2", []string{"make"}}, t0)
	if a.Mark() == b.Mark() || len(a.Mark()) != 32 || strings.Trim(a.Mark(), "0123456789abcdef") != "" {
		t.Errorf("marks %q and %q", a.Mark(), b.Mark())
	}
}
