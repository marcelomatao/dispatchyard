package rules

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

var (
	// ErrForbidden is returned to someone who may not change rules, or not
	// in this way.
	ErrForbidden = errors.New("rules: not allowed")
	// ErrNotFound is returned for a rule the customer does not have.
	ErrNotFound = errors.New("rules: no such rule")
	// ErrNotWaiting is returned when the version named does not wait to be
	// confirmed: it was decided already, or a newer one took its place.
	ErrNotWaiting = errors.New("rules: that version of the rule does not wait to be confirmed")
	// ErrNotInForce is returned when the version named is not the one in
	// force, or the one that was dropped.
	ErrNotInForce = errors.New("rules: that version of the rule is not in force, and was not dropped")
	// ErrNotBefore is returned when no version was in force before the one
	// named.
	ErrNotBefore = errors.New("rules: no version of the rule was in force before this one")
)

// Options configure NewService.
type Options struct {
	// Clock gives the time of each change. Nil means time.Now.
	Clock func() time.Time
	// Policies decide for the rules that hold a policy. With none, no such
	// rule can be proposed, and none answers.
	Policies Policies
}

// Service records changes to the rules in each customer's log and reads
// them back. It decides from the log's head and appends after it, so
// brokers sharing a log agree. It is safe for concurrent use.
type Service struct {
	logs  *views.Logs[*View]
	keys  blocker.Keys
	clock func() time.Time

	policies Policies
}

// NewService returns a Service on store that seals what rules say with keys.
func NewService(store eventlog.Store, keys blocker.Keys, opts Options) *Service {
	s := &Service{logs: views.NewLogs(store, NewView), keys: keys, clock: opts.Clock, policies: opts.Policies}
	if s.clock == nil {
		s.clock = time.Now
	}
	return s
}

// Version is one version of a rule: what it says, who proposed it and when
// (nobody, for one the broker proposed, from the answers to the blockers
// Answers), and, once it is in force, who confirmed it and when.
type Version struct {
	N           int
	Rule        Rule
	ProposedBy  string
	ProposedAt  time.Time
	ConfirmedBy string
	ConfirmedAt time.Time
	// Reversed is how many of its answers people have reversed.
	Reversed int
	Answers  []string
}

// Stored is a rule as the log has it: the version in force, which answers,
// the one that waits to be confirmed, and the one that was in force until
// people reversed ReversalsToDrop of its answers, which do not. At least one
// is set.
type Stored struct {
	ID      string
	InForce *Version
	Waiting *Version
	Dropped *Version
	// Before is the version that was in force before the last one confirmed,
	// which Rollback puts back, or nil.
	Before *Version
	// ended is set instead for a rule that List leaves out, and since is the
	// seq of the last decision against it.
	ended *Version
	since uint64
}

func (s Stored) live() bool { return s.ended == nil }

// Propose records each of rs that customer c does not have already, by an
// admin or a person who may answer level A. Each waits to be confirmed: a
// new rule, or a new version of the rule for its kind and repository. A
// rule that is in force or waits as it is given is left alone (one that was
// dropped waits again), and so is
// every rule c has that rs does not name. It records all or, on an error,
// none, and returns how many wait because of it: ErrForbidden,
// or ErrInvalid for a rule that breaks the format, two for one kind and
// repository, or more than MaxRules in all.
func (s *Service) Propose(ctx context.Context, by role.Identity, c eventlog.CustomerID, rs []Rule) (int, error) {
	if !mayPropose(by) {
		return 0, fmt.Errorf("%w: only an admin or an operator proposes a rule", ErrForbidden)
	}
	for i, r := range rs {
		if err := r.Check(); err != nil {
			return 0, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if r.Policy != nil {
			if err := s.policies.check(ctx, *r.Policy); err != nil {
				return 0, fmt.Errorf("rule %d: %w", i+1, err)
			}
		}
		for _, o := range rs[:i] {
			if r.sameScope(o) {
				return 0, invalidf("rule %d is for the same kind and repo as another", i+1)
			}
		}
	}
	at, n := s.now(), 0
	err := s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		have, err := s.open(ctx, c, v, true)
		if err != nil {
			return nil, err
		}
		total := count(have)
		var events []eventlog.Event
		for _, r := range rs {
			id, next, same := place(have, v, r)
			if same {
				continue
			}
			if !slices.ContainsFunc(have, func(h Stored) bool { return h.ID == id && h.live() }) {
				total++
			}
			e, err := s.proposal(ctx, c, id, next, r, by.Name, nil, at)
			if err != nil {
				return nil, err
			}
			events = append(events, e)
		}
		if total > MaxRules {
			return nil, views.Refusal(invalidf("the customer would have %d rules, over %d", total, MaxRules))
		}
		n = len(events)
		return events, nil
	})
	if err != nil {
		return 0, wrap("propose", err)
	}
	return n, nil
}

// count is how many of have List shows.
func count(have []Stored) int {
	n := 0
	for _, h := range have {
		if h.live() {
			n++
		}
	}
	return n
}

// place returns the rule r is a version of and that version's number, a new
// rule's id and 1 when there is none, and whether r is there already.
func place(have []Stored, v *View, r Rule) (id string, next int, same bool) {
	for _, h := range have {
		for _, x := range []*Version{h.InForce, h.Waiting, h.Dropped, h.ended} {
			if x != nil && x.Rule.sameScope(r) {
				id = h.ID
				same = same || (x == h.InForce || x == h.Waiting) && x.Rule.Equal(r)
			}
		}
	}
	if id == "" {
		return "rul_" + rand.Text(), 1, false
	}
	return id, v.byID[id].Last + 1, same
}

// Confirm puts version n of customer c's rule id in force, by a person who
// may answer the blockers it will answer (answer.ForPerson at level A). It
// must be the version that waits (ErrNotWaiting), so nobody confirms
// something other than what they read.
func (s *Service) Confirm(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error {
	if err := s.mayConfirm(by); err != nil {
		return err
	}
	return s.decide(ctx, ConfirmedType, by, c, id, n)
}

// Rollback puts the version of customer c's rule id that was in force before
// version n (ErrNotBefore when there was none) back in force in its place, by
// a person who may confirm it. Version n must be the one in force or the one
// that was dropped (ErrNotInForce), so nobody rolls back another than the one
// they read.
func (s *Service) Rollback(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error {
	if err := s.mayConfirm(by); err != nil {
		return err
	}
	return s.decide(ctx, RolledBackType, by, c, id, n)
}

// mayConfirm returns ErrForbidden unless by is a person who may answer the
// blockers a rule answers.
func (s *Service) mayConfirm(by role.Identity) error {
	if _, _, err := answer.ForPerson(by, blocker.LevelA, s.clock(), 0); err != nil {
		return fmt.Errorf("%w: only a person who may answer level A puts a rule in force: %w", ErrForbidden, err)
	}
	return nil
}

// Reject drops version n of customer c's rule id, which must be the one
// that waits (ErrNotWaiting). A version in force stays.
func (s *Service) Reject(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error {
	if !mayPropose(by) {
		return fmt.Errorf("%w: only an admin or an operator rejects a rule", ErrForbidden)
	}
	return s.decide(ctx, RejectedType, by, c, id, n)
}

// Remove ends customer c's rule id, whose version n must be the one in force
// or the one that was dropped (ErrNotInForce): it answers nothing more.
func (s *Service) Remove(ctx context.Context, by role.Identity, c eventlog.CustomerID, id string, n int) error {
	if !mayPropose(by) {
		return fmt.Errorf("%w: only an admin or an operator removes a rule", ErrForbidden)
	}
	return s.decide(ctx, RemovedType, by, c, id, n)
}

// decide records what by decided about version n of rule id.
func (s *Service) decide(ctx context.Context, typ string, by role.Identity, c eventlog.CustomerID, id string, n int) error {
	err := s.logs.Append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		r, ok := v.byID[id]
		last := cmp.Or(r.InForce, r.Dropped) // one of them at most is set
		d := eventData{ID: id}
		switch {
		case !ok || !r.live():
			return nil, views.Refusal(ErrNotFound)
		case typ == ConfirmedType || typ == RejectedType:
			if r.Waiting == nil || r.Waiting.N != n {
				return nil, views.Refusal(ErrNotWaiting)
			}
			d.Version = n
		case last == nil || last.N != n:
			return nil, views.Refusal(ErrNotInForce)
		case typ == RolledBackType:
			if r.Before == nil {
				return nil, views.Refusal(ErrNotBefore)
			}
			d.Version = r.Before.N
		}
		e, err := newEvent(c, typ, d, by.Name, s.now())
		if err != nil {
			return nil, err
		}
		return []eventlog.Event{e}, nil
	})
	return wrap("record", err)
}

// List returns customer c's rules, in the order they were first proposed,
// without those that ended.
func (s *Service) List(ctx context.Context, c eventlog.CustomerID) ([]Stored, error) {
	var out []Stored
	err := s.logs.Read(ctx, c, func(v *View) (err error) {
		out, err = s.open(ctx, c, v, false)
		return err
	})
	return out, wrap("read", err)
}

// inForce returns the seq of customer c's last change to its rules, and
// whether any is in force.
func (s *Service) inForce(ctx context.Context, c eventlog.CustomerID) (changed uint64, some bool, err error) {
	err = s.logs.Read(ctx, c, func(v *View) error {
		changed = v.changed
		for _, r := range v.byID {
			some = some || r.InForce != nil
		}
		return nil
	})
	return changed, some, wrap("read", err)
}

// open returns c's rules with what they say, and if ended is set the ended
// ones too. One whose text was removed is left out: it covers nothing any
// more.
func (s *Service) open(ctx context.Context, c eventlog.CustomerID, v *View, ended bool) ([]Stored, error) {
	var out []Stored
	for _, r := range v.entries() {
		if !ended && !r.live() {
			continue
		}
		st := Stored{ID: r.ID, since: r.Since}
		var err error
		for _, x := range []struct {
			to   **Version
			from *version
		}{{&st.InForce, r.InForce}, {&st.Waiting, r.Waiting}, {&st.Dropped, r.Dropped}, {&st.Before, r.Before}, {&st.ended, r.Ended}} {
			if *x.to, err = s.openVersion(ctx, c, r.ID, x.from); err != nil {
				break
			}
		}
		if errors.Is(err, sealing.ErrRecordRemoved) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *Service) openVersion(ctx context.Context, c eventlog.CustomerID, id string, x *version) (*Version, error) {
	if x == nil {
		return nil, nil
	}
	plain, err := s.keys.Decrypt(ctx, c, id, x.Sealed, binding(id, x.N))
	if err != nil {
		return nil, fmt.Errorf("open version %d of %s: %w", x.N, id, err)
	}
	defer clear(plain)
	out := &Version{N: x.N, ProposedBy: x.ProposedBy, ProposedAt: x.ProposedAt,
		ConfirmedBy: x.ConfirmedBy, ConfirmedAt: x.ConfirmedAt, Reversed: x.Reversed, Answers: x.Answers}
	if err := json.Unmarshal(plain, &out.Rule); err != nil {
		return nil, fmt.Errorf("%w: version %d of %s does not decode", ErrMalformed, x.N, id)
	}
	return out, nil
}

// proposal returns the event that records version n of rule id, proposed by
// the person by, or by the broker from the answers to the blockers answers.
func (s *Service) proposal(ctx context.Context, c eventlog.CustomerID, id string, n int, r Rule, by string, answers []string, at time.Time) (eventlog.Event, error) {
	plain, err := json.Marshal(r)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("encode: %w", err)
	}
	sealed, err := s.keys.Encrypt(ctx, c, id, plain, binding(id, n))
	clear(plain)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("seal: %w", err)
	}
	return newEvent(c, ProposedType, eventData{ID: id, Version: n, Sealed: sealed, Answers: answers}, by, at)
}

func (s *Service) now() time.Time { return s.clock().UTC().Truncate(time.Second) }

// mayPropose reports whether id may put rules in, reject and remove them:
// an admin, or a person who may answer the blockers a rule answers. None of
// these makes a rule answer.
func mayPropose(id role.Identity) bool {
	return id.Name != "" && (role.Allows(id, role.Manage) || role.MayAnswer(id, role.LevelA))
}

// wrap says what failed, but leaves this package's own errors as they are.
func wrap(what string, err error) error {
	for _, own := range []error{ErrInvalid, ErrNotFound, ErrNotWaiting, ErrNotInForce, ErrNotBefore, ErrMalformed} {
		if errors.Is(err, own) {
			return err
		}
	}
	if err != nil {
		return fmt.Errorf("rules: %s: %w", what, err)
	}
	return nil
}
