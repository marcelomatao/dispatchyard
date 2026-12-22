package join

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Errors of the service. A code's errors say nothing more to its holder
// than that it does not work, so a guess learns nothing.
var (
	ErrBadCode   = errors.New("join: the join code is unknown, used or expired")
	ErrNotJoined = errors.New("join: the certificate is not the machine's latest")
	ErrInvalid   = errors.New("join: invalid")
)

// Defaults and bounds of the codes' and the certificates' lives.
const (
	DefaultCodeTTL = 10 * time.Minute
	MaxCodeTTL     = time.Hour
	DefaultCertTTL = time.Hour
	codePrefix     = "dyj1"
)

// Options configure NewService.
type Options struct {
	// CA issues the machines' certificates. Required.
	CA *machine.CA
	// Clock says when it is; nil means time.Now.
	Clock func() time.Time
	// CodeTTL is how long a code works, at most MaxCodeTTL; zero means
	// DefaultCodeTTL. CertTTL is how long a certificate lasts; zero means
	// DefaultCertTTL.
	CodeTTL, CertTTL time.Duration
}

// Service makes join codes and trades them, and certificates, for
// certificates. It is safe for concurrent use.
type Service struct {
	store eventlog.Store
	opts  Options

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerView
}

type customerView struct {
	mu sync.Mutex
	r  *views.Runner[*View]
}

// NewService returns a Service on store.
func NewService(store eventlog.Store, opts Options) (*Service, error) {
	if opts.CA == nil || opts.CodeTTL < 0 || opts.CodeTTL > MaxCodeTTL || opts.CertTTL < 0 {
		return nil, fmt.Errorf("%w: a join service needs a CA, a code life up to an hour and a certificate life", ErrInvalid)
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.CodeTTL == 0 {
		opts.CodeTTL = DefaultCodeTTL
	}
	if opts.CertTTL == 0 {
		opts.CertTTL = DefaultCertTTL
	}
	return &Service{store: store, opts: opts, byCustomer: make(map[eventlog.CustomerID]*customerView)}, nil
}

// MakeCode makes a join code for customer c's machine called name, by
// actor, and returns it with when it expires. The code is shown once:
// only its SHA-256 is kept.
func (s *Service) MakeCode(ctx context.Context, c eventlog.CustomerID, actor, name string) (string, time.Time, error) {
	if err := machine.CheckName(name); err != nil {
		return "", time.Time{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	secret := make([]byte, 20)
	if _, err := rand.Read(secret); err != nil {
		return "", time.Time{}, err
	}
	code := codePrefix + "." + string(c) + "." + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret))
	now := s.opts.Clock()
	expires := now.Add(s.opts.CodeTTL).UTC()
	e := newEvent(c, actor, TypeCodeMade, name, now, codeData{CodeHash: hash(code), Machine: name, ExpiresAt: expires})
	if err := s.append(ctx, c, func(*View) ([]eventlog.Event, error) { return []eventlog.Event{e}, nil }); err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

func hash(code string) string {
	h := sha256.Sum256([]byte(code))
	return hex.EncodeToString(h[:])
}
