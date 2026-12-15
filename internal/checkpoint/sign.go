package checkpoint

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// MaxKeyIDSize is the longest key id, in bytes.
const MaxKeyIDSize = 64

// Sentinel errors. The *Error that wraps one names the customer and the seq.
var (
	// ErrInvalid is returned for a checkpoint, key or setting that is not allowed.
	ErrInvalid = errors.New("checkpoint: invalid")
	// ErrBadSignature is returned for a signature that does not verify.
	ErrBadSignature = errors.New("checkpoint: bad signature")
	// ErrUnknownKey is returned for a checkpoint signed by a key not trusted.
	ErrUnknownKey = errors.New("checkpoint: unknown signing key")
)

// Error names the customer and seq where a check failed. Kind is one of the
// sentinel errors, so errors.Is matches it.
type Error struct {
	Kind     error
	Customer eventlog.CustomerID
	Seq      uint64
	Reason   string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%v at seq %d of customer %q: %s", e.Kind, e.Seq, e.Customer, e.Reason)
}

func (e *Error) Unwrap() error { return e.Kind }

func newError(kind error, c Checkpoint, format string, args ...any) *Error {
	return &Error{Kind: kind, Customer: c.Customer, Seq: c.Anchor.Seq, Reason: fmt.Sprintf(format, args...)}
}

// validate checks the fields that are signed.
func (c Checkpoint) validate() error {
	switch {
	case c.Customer == "":
		return fmt.Errorf("%w: customer is empty", ErrInvalid)
	case len(c.Customer) > eventlog.MaxFieldSize:
		return fmt.Errorf("%w: customer is over %d bytes", ErrInvalid, eventlog.MaxFieldSize)
	case c.Anchor.Seq == 0:
		return fmt.Errorf("%w: seq is 0; a checkpoint covers at least one event", ErrInvalid)
	case c.Time.IsZero():
		return fmt.Errorf("%w: time is not set", ErrInvalid)
	}
	return validKeyID(c.KeyID)
}

// Signer signs checkpoints with one Ed25519 private key. It never prints the
// key, so logging one by mistake does not leak it.
type Signer struct {
	id  string
	key ed25519.PrivateKey
}

// NewSigner returns a signer for key, named id. The id is stored in each
// checkpoint and used as a file name, so it is 1 to MaxKeyIDSize letters,
// digits, dots, dashes or underscores, not starting with a dot.
func NewSigner(id string, key ed25519.PrivateKey) (*Signer, error) {
	if err := validKeyID(id); err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: private key is %d bytes, want %d", ErrInvalid, len(key), ed25519.PrivateKeySize)
	}
	return &Signer{id: id, key: append(ed25519.PrivateKey(nil), key...)}, nil
}

// KeyID returns the id the signer puts in its checkpoints.
func (s *Signer) KeyID() string { return s.id }

// PublicKey returns the public half of the signer's key.
func (s *Signer) PublicKey() ed25519.PublicKey {
	pub, _ := s.key.Public().(ed25519.PublicKey) //nolint:errcheck // an ed25519.PrivateKey's Public is always an ed25519.PublicKey
	return pub
}

// Sign returns a checkpoint of customer's log at anchor, taken at the time at,
// which the caller reads from its clock.
func (s *Signer) Sign(customer eventlog.CustomerID, anchor eventlog.Anchor, at time.Time) (Checkpoint, error) {
	c := Checkpoint{Customer: customer, Anchor: anchor, Time: at.UTC().Round(0), KeyID: s.id}
	if err := c.validate(); err != nil {
		return Checkpoint{}, err
	}
	c.Signature = ed25519.Sign(s.key, c.signedBytes())
	return c, nil
}

// String hides the key bytes.
func (s *Signer) String() string { return fmt.Sprintf("checkpoint.Signer(%s, key redacted)", s.id) }

// GoString hides the key bytes from %#v.
func (s *Signer) GoString() string { return s.String() }

// Verifier checks checkpoint signatures against a fixed set of trusted keys.
type Verifier struct {
	keys map[string]ed25519.PublicKey
}

// NewVerifier returns a verifier that trusts keys, by key id. It keeps its own
// copy, so the caller may change the map afterwards.
func NewVerifier(keys map[string]ed25519.PublicKey) (*Verifier, error) {
	v := &Verifier{keys: make(map[string]ed25519.PublicKey, len(keys))}
	for id, pub := range keys {
		if err := validKeyID(id); err != nil {
			return nil, err
		}
		if len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: public key %q is %d bytes, want %d", ErrInvalid, id, len(pub), ed25519.PublicKeySize)
		}
		v.keys[id] = append(ed25519.PublicKey(nil), pub...)
	}
	return v, nil
}

// Verify checks c's signature. It returns an *Error wrapping ErrUnknownKey for
// a key id it does not trust and ErrBadSignature for any signature that does
// not verify, which includes any changed field.
func (v *Verifier) Verify(c Checkpoint) error {
	if err := c.validate(); err != nil {
		return newError(ErrBadSignature, c, "%v", err)
	}
	pub, ok := v.keys[c.KeyID]
	if !ok {
		return newError(ErrUnknownKey, c, "key %q is not trusted", c.KeyID)
	}
	if len(c.Signature) != ed25519.SignatureSize || !ed25519.Verify(pub, c.signedBytes(), c.Signature) {
		return newError(ErrBadSignature, c, "signature by key %q does not verify", c.KeyID)
	}
	return nil
}

// validKeyID checks a key id: see NewSigner.
func validKeyID(id string) error {
	if id == "" || len(id) > MaxKeyIDSize || id[0] == '.' {
		return fmt.Errorf("%w: key id %q must be 1 to %d bytes, not starting with a dot", ErrInvalid, id, MaxKeyIDSize)
	}
	for _, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_'
		if !ok {
			return fmt.Errorf("%w: key id %q has %q; use letters, digits, '.', '-' or '_'", ErrInvalid, id, r)
		}
	}
	return nil
}
