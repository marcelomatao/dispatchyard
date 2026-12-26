// Package stepsign is how an agent vouches for a step that a runner runs
// for it: the agent's own process signs the step's lease, machine and command with a
// key the broker never has, and the runner checks the signature before it
// runs anything. A broker that was taken over can then not make up a step,
// change one, or run one again.
package stepsign

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Window is how far a signature's time may be from the runner's clock.
const Window = 5 * time.Minute

// Unsigned is the grant that lets steps run with no signature.
const Unsigned = "none"

// domain keeps a step's signature from being read as one of anything else.
const domain = "dispatchyard-step-v2"

// Errors of the package. ErrRefused wraps why a step's signature does not
// count.
var (
	ErrRefused = errors.New("stepsign: the step is not signed as this runner needs")
	ErrInvalid = errors.New("stepsign: invalid")
)

// Step is what an agent signs: a command, the lease it runs under, and the
// machine that lease holds, so that it runs nowhere else.
type Step struct {
	Lease, Machine string
	Argv           []string
}

// Signature is an agent's signature of one step, and when it was made. The
// zero Signature is none.
type Signature struct {
	At  time.Time
	Sig []byte
}

// Mark names s for a runner to keep where every runner of its machine looks,
// so that a step runs once whichever of them it is sent to. It says nothing
// of the step.
func (s Signature) Mark() string {
	sum := sha256.Sum256(append([]byte(domain+" used "), s.Sig...))
	return hex.EncodeToString(sum[:16])
}

// MarkFor is the least time a mark is kept: from the first moment a signature
// counts to the last.
const MarkFor = 2 * Window

// message is what is signed: each part by its length and then its bytes, so
// that no two steps have one message, whatever bytes their words hold.
func message(step Step, at time.Time) []byte {
	h := sha256.New()
	part := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	part(domain)
	part(step.Lease)
	part(step.Machine)
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], uint64(at.UnixNano())) //nolint:gosec // the same bits, both ways
	h.Write(t[:])
	for _, a := range step.Argv {
		part(a)
	}
	return h.Sum(nil)
}

// Sign signs step at a time.
func Sign(key ed25519.PrivateKey, step Step, at time.Time) Signature {
	return Signature{At: at, Sig: ed25519.Sign(key, message(step, at))}
}

// Checker checks steps' signatures for one runner. It is safe for
// concurrent use.
type Checker struct {
	keys    map[string][]ed25519.PublicKey // by customer; nil lets steps run unsigned
	now     func() time.Time
	started time.Time

	mu   sync.Mutex
	seen map[string]time.Time // by signature, until it is too old to count
}

// NewChecker reads grant, a runner's step_keys: lines of customer=KEY, a
// customer's agents' public key in base64, as many lines to a customer as
// it has keys, or Unsigned alone. now is the clock, nil meaning time.Now.
func NewChecker(grant string, now func() time.Time) (*Checker, error) {
	if now == nil {
		now = time.Now
	}
	c := &Checker{now: now, started: now(), seen: map[string]time.Time{}}
	if strings.TrimSpace(grant) == Unsigned {
		return c, nil
	}
	c.keys = map[string][]ed25519.PublicKey{}
	for line := range strings.Lines(grant) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		customer, text, _ := strings.Cut(line, "=")
		key, err := base64.StdEncoding.DecodeString(text)
		if err != nil || len(key) != ed25519.PublicKeySize || customer == "" || strings.TrimSpace(customer) != customer {
			return nil, fmt.Errorf("%w: step_keys: %q is not customer=KEY, an Ed25519 public key in base64", ErrInvalid, line)
		}
		c.keys[customer] = append(c.keys[customer], key)
	}
	if len(c.keys) == 0 {
		return nil, fmt.Errorf("%w: step_keys names no key: give customer=KEY lines, or %s to run steps no agent signed",
			ErrInvalid, Unsigned)
	}
	return c, nil
}

// Needed reports whether steps need a signature.
func (c *Checker) Needed() bool { return c.keys != nil }

// Check refuses, with ErrRefused, a step that no key of customer signed,
// one signed more than Window ago or ahead, and one whose signature was
// used already. One signed before the checker was made is refused too,
// since it may have been used before.
func (c *Checker) Check(customer string, step Step, s Signature) error {
	if c.keys == nil {
		return nil
	}
	if len(s.Sig) == 0 {
		return fmt.Errorf("%w: it has no signature", ErrRefused)
	}
	msg := message(step, s.At)
	signed := false
	for _, k := range c.keys[customer] {
		signed = signed || ed25519.Verify(k, msg, s.Sig)
	}
	now := c.now()
	switch {
	case !signed:
		return fmt.Errorf("%w: no key of customer %q signed it", ErrRefused, customer)
	case s.At.Before(now.Add(-Window)) || s.At.After(now.Add(Window)):
		return fmt.Errorf("%w: it was signed at %s, too far from this clock", ErrRefused, s.At.UTC().Format(time.RFC3339))
	case s.At.Before(c.started):
		return fmt.Errorf("%w: it was signed before this runner started: send the step again", ErrRefused)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for sig, at := range c.seen {
		if at.Before(now.Add(-Window)) {
			delete(c.seen, sig)
		}
	}
	if _, used := c.seen[string(s.Sig)]; used {
		return fmt.Errorf("%w: its signature was used already", ErrRefused)
	}
	c.seen[string(s.Sig)] = s.At
	return nil
}
