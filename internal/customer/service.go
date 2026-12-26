package customer

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

var (
	// ErrForbidden is returned when the caller is not an admin.
	ErrForbidden = errors.New("customer: only an admin may create a customer")
	// ErrExists is returned for a customer that exists already.
	ErrExists = errors.New("customer: the customer exists already")
)

// validID is the form of a created customer's id: 1 to 63 lower-case
// letters, digits and hyphens, starting with a letter and not ending with a
// hyphen, like a DNS label.
var validID = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Keys make a customer's key; *sealing.Keyring is one.
type Keys interface {
	EnsureKey(ctx context.Context, c eventlog.CustomerID) error
}

// Options configure NewService.
type Options struct {
	// Clock gives the time a customer is created at. Nil means time.Now.
	Clock func() time.Time
	// Configured are the customers the broker's settings name.
	Configured []eventlog.CustomerID
	// Keys make each new customer's key. Nil makes none: a customer's key
	// is then made by the first field sealed for it.
	Keys Keys
}

// Service creates and lists customers. It decides from the registry's log
// as of its head and appends after it (views.Runner.Append), so brokers
// sharing a log create a customer once. It is safe for concurrent use.
type Service struct {
	store      eventlog.Store
	clock      func() time.Time
	configured []eventlog.CustomerID
	keys       Keys

	mu sync.Mutex // held while r is used
	r  *views.Runner[*View]
}

// NewService returns a Service on store. It refuses settings that name the
// registry's own log as a customer.
func NewService(store eventlog.Store, opts Options) (*Service, error) {
	if slices.Contains(opts.Configured, Registry) {
		return nil, fmt.Errorf("customer: %q is the registry's log and cannot be a customer", Registry)
	}
	s := &Service{store: store, clock: opts.Clock, configured: slices.Clone(opts.Configured), keys: opts.Keys}
	if s.clock == nil {
		s.clock = time.Now
	}
	return s, nil
}

// ValidID reports whether id can be a customer's: 1 to 63 lower-case
// letters, digits and hyphens, starting with a letter and not ending with a
// hyphen.
func ValidID(id eventlog.CustomerID) bool { return validID.MatchString(string(id)) }

// Create creates customer id, by admin. It returns ErrForbidden when admin
// is not an admin with a name, ErrInvalid for an id not of the form above,
// ErrExists for a customer the settings name or that was created already,
// and the key's errors, such as sealing.ErrKeyDestroyed for a customer
// whose key was destroyed; each records nothing.
func (s *Service) Create(ctx context.Context, admin role.Identity, id eventlog.CustomerID) (Customer, error) {
	if !role.Allows(admin, role.Manage) || admin.Name == "" {
		return Customer{}, ErrForbidden
	}
	if !validID.MatchString(string(id)) {
		return Customer{}, fmt.Errorf("%w: 1 to 63 lower-case letters, digits and hyphens, "+
			"starting with a letter and not ending with a hyphen", ErrInvalid)
	}
	if ok, err := s.Exists(ctx, id); err != nil || ok {
		return Customer{}, errors.Join(err, existsIf(ok))
	}
	if s.keys != nil {
		if err := s.keys.EnsureKey(ctx, id); err != nil {
			return Customer{}, fmt.Errorf("customer: make the key of %s: %w", id, err)
		}
	}
	c := Customer{ID: id, CreatedAt: timeOf(s.clock()), CreatedBy: admin.Name}
	e, err := newEvent(Registry, CreatedType, c)
	if err != nil {
		return Customer{}, err
	}
	err = s.use(func(r *views.Runner[*View]) error {
		_, err := r.Append(ctx, func(v *View) ([]eventlog.Event, error) {
			if _, ok := v.Customer(id); ok {
				return nil, ErrExists
			}
			return []eventlog.Event{e}, nil
		})
		return err
	})
	if err != nil {
		return Customer{}, err
	}
	return c, s.open(ctx, c)
}

// List returns the customers the settings name, then those created, in the
// order they were created.
func (s *Service) List(ctx context.Context) ([]Customer, error) {
	out := make([]Customer, 0, len(s.configured))
	for _, id := range s.configured {
		out = append(out, Customer{ID: id, Configured: true})
	}
	var created []Customer
	err := s.read(ctx, func(v *View) { created = v.Customers() })
	return append(out, created...), err
}

// Exists reports whether customer id is one the settings name or one that
// was created.
func (s *Service) Exists(ctx context.Context, id eventlog.CustomerID) (bool, error) {
	if slices.Contains(s.configured, id) {
		return true, nil
	}
	var ok bool
	err := s.read(ctx, func(v *View) { _, ok = v.Customer(id) })
	return ok, err
}

// open appends OpenedType to c's own log when it has no event yet. A log
// that has one, even appended by a broker racing this one, is kept as it is.
func (s *Service) open(ctx context.Context, c Customer) error {
	head, err := s.store.Head(ctx, c.ID)
	if err != nil || head.Seq != 0 {
		return wrapf(err, "read the head of %s's log", c.ID)
	}
	e, err := newEvent(c.ID, OpenedType, c)
	if err != nil {
		return err
	}
	err = s.store.Append(ctx, head, []eventlog.Event{e.Seal(head)})
	if errors.Is(err, eventlog.ErrConflict) {
		return nil
	}
	return wrapf(err, "open %s's log", c.ID)
}

// read calls fn with the registry's view, caught up with the log.
func (s *Service) read(ctx context.Context, fn func(*View)) error {
	return s.use(func(r *views.Runner[*View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return fmt.Errorf("customer: read the registry: %w", err)
		}
		r.Read(func(v *View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}

// use calls fn with the registry's runner, one call at a time. A runner
// stays stopped after an error, so after any error but ErrExists it is
// dropped, and the next call starts a new one from the log.
func (s *Service) use(fn func(*views.Runner[*View]) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.r == nil {
		s.r = views.New(s.store, Registry, NewView)
	}
	err := fn(s.r)
	if err != nil && !errors.Is(err, ErrExists) {
		s.r = nil
	}
	return err
}

func existsIf(ok bool) error {
	if ok {
		return ErrExists
	}
	return nil
}

func wrapf(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("customer: "+format+": %w", append(args, err)...)
}

// timeOf truncates t to whole seconds in UTC, as the events record it.
func timeOf(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }
