package lease

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// The kinds of step a lease may be for.
var kinds = []string{"build", "test", "render", "model_call"}

// Kinds returns the kinds of step a lease may be for.
func Kinds() []string { return slices.Clone(kinds) }

// The longest repo and command, in characters, as the MCP schemas allow.
const (
	MaxRepo    = 256
	MaxCommand = 1024
)

var (
	// ErrNoLease is returned for a lease that does not exist or is not the
	// caller's own; the two are not told apart.
	ErrNoLease = errors.New("lease: no such lease")
	// ErrNoSession is returned for a session that does not exist or is not
	// the caller's agent's; the two are not told apart.
	ErrNoSession = errors.New("lease: no such session of this agent")
	// ErrStaleSession is returned for a session of the caller's agent
	// whose heartbeats stopped.
	ErrStaleSession = errors.New("lease: the session is stale")
	// ErrMove is returned for a move the lease cannot make from its state.
	ErrMove = errors.New("lease: the lease cannot make that move")
	// ErrStartToken is a start on a node agent whose lease was requested
	// with a start token, without that token.
	ErrStartToken = errors.New("lease: the lease's start token is missing or wrong")
	// ErrNotOwner is an answer for a lease's owner from someone who may
	// not give it.
	ErrNotOwner = errors.New("lease: only the lease's owner, or someone cleared to stand in, may answer for it")
	// ErrInvalid is returned for a caller or an input that cannot be taken.
	ErrInvalid = errors.New("lease: invalid input")
	// ErrQueueFull is a request that would wait in the queue past the
	// policy's most queued leases for its agent or its customer.
	ErrQueueFull = errors.New("lease: too many leases are queued")
	// ErrHoldsMachine is the ErrMove of a granted lease that holds a
	// machine, which its agent does not start itself.
	ErrHoldsMachine = fmt.Errorf("%w: the lease holds a machine", ErrMove)
)

// DefaultGrantLapse is how long a grant waits for its step to start.
const DefaultGrantLapse = 5 * time.Minute

// Options configure NewService.
type Options struct {
	// Clock gives the time of every move. Nil means time.Now.
	Clock func() time.Time
	// GrantLapse is how long a grant waits for its step to start before
	// it lapses; zero means DefaultGrantLapse.
	GrantLapse time.Duration
	// Policy is what admission decides by. One with no floors means
	// DefaultPolicy.
	Policy Policy
	// KeepAll keeps every released lease in memory, not only the latest: for
	// reading one log once, as a replay does, never for a broker.
	KeepAll bool
}

// Service makes the moves of leases, as events in each customer's log. It
// is safe for concurrent use.
type Service struct {
	logs  *logs
	clock func() time.Time
	lapse time.Duration
}

// NewService returns a Service on store.
func NewService(store eventlog.Store, opts Options) *Service {
	p := opts.Policy
	if p.Floors == nil {
		p = DefaultPolicy()
	}
	// A policy made before these limits existed gets their defaults.
	d := DefaultPolicy()
	if p.EstimateTimes == 0 {
		p.EstimateTimes = d.EstimateTimes
	}
	if p.StaleAfter == 0 {
		p.StaleAfter = d.StaleAfter
	}
	if p.QueuedPerAgent == 0 && p.QueuedPerCustomer == 0 {
		p.QueuedPerAgent, p.QueuedPerCustomer = d.QueuedPerAgent, d.QueuedPerCustomer
	}
	s := &Service{logs: newLogs(store, func() *View { v := newView(p); v.keepAll = opts.KeepAll; return v }), clock: opts.Clock, lapse: opts.GrantLapse}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.lapse <= 0 {
		s.lapse = DefaultGrantLapse
	}
	return s
}

// Request opens a lease for h's step, with the step's own estimate, and
// admits it at once unless queued steps are ahead of it: it returns the
// lease granted, or queued with why it waits. The session must be a live one of h's agent
// (ErrNoSession, ErrStaleSession). The repo and command are text from the agent:
// known secret shapes in them are masked before they are stored.
func (s *Service) Request(ctx context.Context, h Holder, step Step, estimate Amounts) (Lease, error) {
	return s.request(ctx, h, step, estimate, "")
}

// RequestStartable asks for a lease as Request does, and also returns its
// start token: a secret that only the caller learns, since the log keeps
// only its SHA-256. A node agent starts the lease's step only for a
// process that shows it, so a lease id alone, which the board and the
// log show, starts nothing.
func (s *Service) RequestStartable(ctx context.Context, h Holder, step Step, estimate Amounts) (Lease, string, error) {
	token := "lst_" + rand.Text()
	l, err := s.request(ctx, h, step, estimate, startHash(token))
	if err != nil {
		return Lease{}, "", err
	}
	return l, token, nil
}

// taskClass is what a task class looks like.
var taskClass = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// maxTaskClass is the longest task class, in characters.
const maxTaskClass = 64

// checkCall refuses a step whose fields for model calls alone cannot be
// taken.
func checkCall(s Step) error {
	switch {
	case s.Kind != "model_call" && (s.TaskClass != "" || s.Level != "" || s.CanWait):
		return fmt.Errorf("%w: task_class, level and can_wait are for a model_call", ErrInvalid)
	case s.TaskClass != "" && (len(s.TaskClass) > maxTaskClass || !taskClass.MatchString(s.TaskClass)):
		return fmt.Errorf("%w: a task_class is up to %d lower-case letters and digits, with single hyphens between them", ErrInvalid, maxTaskClass)
	case s.Level != "" && !slices.Contains([]string{"A", "B", "C", "D"}, s.Level):
		return fmt.Errorf("%w: level %q, want A, B, C or D", ErrInvalid, s.Level)
	case s.Level != "" && s.TaskClass == "":
		return fmt.Errorf("%w: a level goes with a task_class", ErrInvalid)
	}
	return nil
}

// startHash is what the log keeps of a start token.
func startHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Service) request(ctx context.Context, h Holder, step Step, estimate Amounts, hash string) (Lease, error) {
	if h.Customer == "" || h.SessionID == "" || h.Agent == "" {
		return Lease{}, fmt.Errorf("%w: the caller has no customer, session or agent name", ErrInvalid)
	}
	if !slices.Contains(kinds, step.Kind) {
		return Lease{}, fmt.Errorf("%w: kind %q, want one of %v", ErrInvalid, step.Kind, kinds)
	}
	if step.Urgency != "" && !slices.Contains(Urgencies(), step.Urgency) {
		return Lease{}, fmt.Errorf("%w: urgency %q, want one of %v", ErrInvalid, step.Urgency, Urgencies())
	}
	if err := checkCall(step); err != nil {
		return Lease{}, err
	}
	if err := checkText("repo", step.Repo, MaxRepo); err != nil {
		return Lease{}, err
	}
	if err := checkText("command", step.Command, MaxCommand); err != nil {
		return Lease{}, err
	}
	step.Repo, step.Command = mask.Mask(step.Repo), mask.Mask(step.Command)
	id := "lse_" + rand.Text()
	var out Lease
	_, err := s.logs.append(ctx, h.Customer, func(v *View) ([]eventlog.Event, error) {
		switch sess, ok := v.Session(h.SessionID); {
		case !ok || sess.Agent != h.Agent:
			return nil, ErrNoSession
		case sess.Stale:
			return nil, ErrStaleSession
		}
		if err := v.policy.checkEstimate(step.Kind, estimate); err != nil {
			return nil, err
		}
		now := s.clock()
		// A step waits behind the queued steps ahead of it, which get room
		// first, in the leader's next sweep.
		d := decision{reason: aheadReason(v.ahead(step.Urgency, now))}
		if v.ahead(step.Urgency, now) == 0 {
			d = v.admit(Lease{ID: id, Agent: h.Agent, Step: step, Estimate: estimate, State: Requested}, now)
		}
		if d.reason != "" {
			if err := v.roomToQueue(h.Agent, step); err != nil {
				return nil, err
			}
		}
		next := queued(h.Customer, id, d.reason, now)
		if d.reason == "" {
			next = granted(h.Customer, id, d, now.Add(s.lapse), now)
		}
		return []eventlog.Event{requested(h, id, step, estimate, hash, now), next}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: request: %w", err)
	}
	return out, nil
}

// Read catches customer c's leases up with the log and calls fn with them.
// fn must not keep the view or change it.
func (s *Service) Read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return s.logs.read(ctx, c, fn)
}

func checkText(name, v string, maxChars int) error {
	if v == "" {
		return fmt.Errorf("%w: no %s", ErrInvalid, name)
	}
	if !utf8.ValidString(v) {
		return fmt.Errorf("%w: %s is not UTF-8", ErrInvalid, name)
	}
	if n := utf8.RuneCountInString(v); n > maxChars {
		return fmt.Errorf("%w: %s is %d characters, over %d", ErrInvalid, name, n, maxChars)
	}
	return nil
}
