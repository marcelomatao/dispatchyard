package oidc

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

// Errors a Store returns.
var (
	// ErrNotFound is returned for a key with no live entry.
	ErrNotFound = errors.New("oidc: not found")
	// ErrFull is returned when a store has no room left for a new entry.
	ErrFull = errors.New("oidc: store is full")
)

// Session is a signed-in person, as the provider's ID token named them.
type Session struct {
	// Subject and Issuer together identify the person.
	Subject string
	Issuer  string
	// Email is the email claim, if the token had one, and EmailVerified
	// the email_verified claim.
	Email         string
	EmailVerified bool
	// Groups is the groups claim, if the token had one. Roles are read from
	// it later.
	Groups []string
	// AuthTime is when the person last signed in at the provider: the
	// token's auth_time, or else when the broker received the token.
	AuthTime time.Time
	// Created is when the session began and LastSeen when it was last used.
	Created  time.Time
	LastSeen time.Time
	// ExpiresAt is when the session ends unless it is used again: the
	// earlier of its idle and absolute ends.
	ExpiresAt time.Time
	// FormToken is a random value made with the session, which its pages'
	// forms carry and a post must send back, so a form posted from another
	// site is refused. It is not the session id, which only the cookie
	// holds.
	FormToken string
}

// Login is a sign-in under way: what the callback needs to finish it.
type Login struct {
	// State is sent to the provider and must come back unchanged.
	State string
	// Nonce is sent to the provider and must come back in the ID token.
	Nonce string
	// Verifier is the PKCE code verifier.
	Verifier string
	// ReturnTo is the same-origin path to go to once signed in.
	ReturnTo string
	// MaxAge, when not zero, is the oldest sign-in the provider may report:
	// a fresh sign-in was asked for.
	MaxAge time.Duration
	// ExpiresAt is when the sign-in may no longer be finished.
	ExpiresAt time.Time
}

// Store keeps sessions and sign-ins under way on the server. Keys are hashes
// of the cookie values, never the values, so a copy of the store lets no one
// in. An entry past its ExpiresAt is gone.
type Store interface {
	// PutSession adds or replaces the session at key.
	PutSession(ctx context.Context, key string, s Session) error
	// Session returns the session at key, or ErrNotFound.
	Session(ctx context.Context, key string) (Session, error)
	// TouchSession sets the LastSeen and ExpiresAt of the session at key,
	// or returns ErrNotFound when there is none, so a request that ends
	// after a sign-out cannot bring the session back.
	TouchSession(ctx context.Context, key string, lastSeen, expiresAt time.Time) error
	// DeleteSession removes the session at key, if there is one.
	DeleteSession(ctx context.Context, key string) error
	// PutLogin adds a sign-in under way.
	PutLogin(ctx context.Context, key string, l Login) error
	// TakeLogin returns the sign-in at key and removes it, so it can be
	// used only once, or returns ErrNotFound.
	TakeLogin(ctx context.Context, key string) (Login, error)
}

// defaultMaxEntries bounds each map of a MemoryStore. Sign-ins under way are
// made by anyone who opens /auth/login, so their number must not grow
// without end; a broker that one team uses has far fewer.
const defaultMaxEntries = 10000

// MemoryStore is a Store in memory, for a single broker. Its entries are lost
// when the broker stops, so everyone signs in again.
type MemoryStore struct {
	now        func() time.Time
	maxEntries int

	mu       sync.Mutex
	sessions map[string]Session
	logins   map[string]Login
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore returns an empty MemoryStore that reads the time from now.
func NewMemoryStore(now func() time.Time) *MemoryStore {
	return &MemoryStore{
		now:        now,
		maxEntries: defaultMaxEntries,
		sessions:   make(map[string]Session),
		logins:     make(map[string]Login),
	}
}

// PutSession adds or replaces the session at key. It returns ErrFull when
// the store holds its maximum of live sessions and key is new.
func (m *MemoryStore) PutSession(_ context.Context, key string, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sessions[key]; !ok && !room(m, m.sessions) {
		return ErrFull
	}
	s.Groups = slices.Clone(s.Groups)
	m.sessions[key] = s
	return nil
}

// Session returns the session at key, or ErrNotFound.
func (m *MemoryStore) Session(_ context.Context, key string) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok {
		return Session{}, ErrNotFound
	}
	if !m.now().Before(s.ExpiresAt) {
		delete(m.sessions, key)
		return Session{}, ErrNotFound
	}
	s.Groups = slices.Clone(s.Groups)
	return s, nil
}

// TouchSession sets the LastSeen and ExpiresAt of the session at key, or
// returns ErrNotFound.
func (m *MemoryStore) TouchSession(_ context.Context, key string, lastSeen, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok || !m.now().Before(s.ExpiresAt) {
		delete(m.sessions, key)
		return ErrNotFound
	}
	s.LastSeen, s.ExpiresAt = lastSeen, expiresAt
	m.sessions[key] = s
	return nil
}

// DeleteSession removes the session at key, if there is one.
func (m *MemoryStore) DeleteSession(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, key)
	return nil
}

// PutLogin adds a sign-in under way. It returns ErrFull when the store holds
// its maximum of live sign-ins.
func (m *MemoryStore) PutLogin(_ context.Context, key string, l Login) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !room(m, m.logins) {
		return ErrFull
	}
	m.logins[key] = l
	return nil
}

// TakeLogin returns the sign-in at key and removes it, or returns
// ErrNotFound.
func (m *MemoryStore) TakeLogin(_ context.Context, key string) (Login, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.logins[key]
	delete(m.logins, key)
	if !ok || !m.now().Before(l.ExpiresAt) {
		return Login{}, ErrNotFound
	}
	return l, nil
}

// room reports whether entries may take one more, sweeping the expired
// entries first when it is full. The caller holds m.mu.
func room[V interface{ expiry() time.Time }](m *MemoryStore, entries map[string]V) bool {
	if len(entries) < m.maxEntries {
		return true
	}
	now := m.now()
	maps.DeleteFunc(entries, func(_ string, v V) bool { return !now.Before(v.expiry()) })
	return len(entries) < m.maxEntries
}

func (s Session) expiry() time.Time { return s.ExpiresAt }
func (l Login) expiry() time.Time   { return l.ExpiresAt }
