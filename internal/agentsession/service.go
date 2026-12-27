package agentsession

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// Defaults for Options.
const (
	// DefaultHeartbeatEvery is how often agents are asked to heartbeat.
	DefaultHeartbeatEvery = 30 * time.Second
	// DefaultMissedBeats is how many heartbeats a session may miss before
	// it is due to be marked stale.
	DefaultMissedBeats = 3
)

// The longest label and doing, in characters, as the MCP schemas allow.
const (
	MaxLabel = 128
	MaxDoing = 200
)

// A session's id may be 128 of idChars; rand.Text has 26 of them.
const (
	maxPrefix = 100
	idChars   = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
)

var (
	// ErrNoSession is returned for a session that does not exist or is not
	// the caller's own; the two are not told apart.
	ErrNoSession = errors.New("agentsession: no such session")
	// ErrInvalid is returned for a caller or an input that cannot be taken.
	ErrInvalid = errors.New("agentsession: invalid input")
)

// Options configure New.
type Options struct {
	// Clock gives the time of every event. Nil means time.Now.
	Clock func() time.Time
	// HeartbeatEvery is how often agents are asked to heartbeat; under one
	// second, DefaultHeartbeatEvery. MissedBeats is how many they may
	// miss before their session is due to be marked stale; under one,
	// DefaultMissedBeats.
	HeartbeatEvery time.Duration
	MissedBeats    int
}

// Service registers agents' sessions and records their heartbeats, as
// events in each customer's log. It is safe for concurrent use.
type Service struct {
	logs   *logs
	clock  func() time.Time
	every  time.Duration
	missed int
}

// New returns a Service on store.
func New(store eventlog.Store, opts Options) *Service {
	s := &Service{logs: newLogs(store), clock: opts.Clock, every: opts.HeartbeatEvery, missed: opts.MissedBeats}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.every < time.Second {
		s.every = DefaultHeartbeatEvery
	}
	s.every = s.every.Truncate(time.Second)
	if s.missed < 1 {
		s.missed = DefaultMissedBeats
	}
	return s
}

// Register starts a new session for a, with an optional label, and returns
// it. The label is text from the agent: known secret shapes in it are
// masked before it is stored. Each call starts another session: there is no way to name one to
// resume, and an earlier session whose agent stopped heartbeating goes stale
// by itself.
func (s *Service) Register(ctx context.Context, a Agent, label string) (Session, error) {
	return s.RegisterAs(ctx, a, "", label)
}

// RegisterAs is Register with an id that starts with prefix, which holds only
// letters, digits, _ and -. What the session raises names that id in the log,
// so a caller that knows the prefix finds it there also once no view holds
// the session.
func (s *Service) RegisterAs(ctx context.Context, a Agent, prefix, label string) (Session, error) {
	if len(prefix) > maxPrefix || strings.Trim(prefix, idChars) != "" {
		return Session{}, fmt.Errorf("%w: a session id cannot start with %q", ErrInvalid, prefix)
	}
	if err := checkAgent(a); err != nil {
		return Session{}, err
	}
	if err := checkText("label", label, MaxLabel); err != nil {
		return Session{}, err
	}
	label = mask.Mask(label)
	id := prefix + rand.Text()
	var out Session
	_, err := s.logs.append(ctx, a.Customer, func(*View) ([]eventlog.Event, error) {
		now := s.clock()
		return []eventlog.Event{registered(a, id, label, s.every, now, s.staleAt(now))}, nil
	}, func(v *View) { out, _ = v.Session(id) })
	if err != nil {
		return Session{}, fmt.Errorf("agentsession: register: %w", err)
	}
	return out, nil
}

// Heartbeat records that a's session id is alive, doing what doing says
// (empty keeps what it last said; known secret shapes in it are masked
// before it is stored), and returns the session with its new
// deadline. A stale session comes back alive. A session that does not exist
// or is not a's gives ErrNoSession, and nothing is recorded.
func (s *Service) Heartbeat(ctx context.Context, a Agent, id, doing string) (Session, error) {
	if err := checkAgent(a); err != nil {
		return Session{}, err
	}
	if err := checkText("doing", doing, MaxDoing); err != nil {
		return Session{}, err
	}
	doing = mask.Mask(doing)
	var out Session
	_, err := s.logs.append(ctx, a.Customer, func(v *View) ([]eventlog.Event, error) {
		if got, ok := v.Session(id); !ok || got.Agent != a.Name {
			return nil, ErrNoSession
		}
		now := s.clock()
		return []eventlog.Event{heartbeat(a, id, doing, now, s.staleAt(now))}, nil
	}, func(v *View) { out, _ = v.Session(id) })
	if err != nil {
		return Session{}, fmt.Errorf("agentsession: heartbeat: %w", err)
	}
	return out, nil
}

// Read catches customer c's sessions up with the log and calls fn with
// them. fn must not keep the view or change it.
func (s *Service) Read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return s.logs.read(ctx, c, fn)
}

func (s *Service) staleAt(now time.Time) time.Time {
	return now.Add(time.Duration(s.missed) * s.every)
}

func checkAgent(a Agent) error {
	if a.Customer == "" || a.Name == "" {
		return fmt.Errorf("%w: the caller has no customer or no agent name", ErrInvalid)
	}
	return nil
}

func checkText(name, v string, maxChars int) error {
	if !utf8.ValidString(v) {
		return fmt.Errorf("%w: %s is not UTF-8", ErrInvalid, name)
	}
	if n := utf8.RuneCountInString(v); n > maxChars {
		return fmt.Errorf("%w: %s is %d characters, over %d", ErrInvalid, name, n, maxChars)
	}
	return nil
}
