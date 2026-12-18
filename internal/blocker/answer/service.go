package answer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Errors of Service.
var (
	// ErrNoBlocker is returned for a blocker the customer's log does not
	// hold, and, to the agent waiting on it, for a blocker another agent
	// raised; the two are not told apart.
	ErrNoBlocker = errors.New("answer: no such blocker")
	// ErrAnswered is returned for a blocker that has its answer already. A
	// blocker gets one answer, so every agent that waits on it is given the
	// same one.
	ErrAnswered = errors.New("answer: the blocker is answered already")
	// ErrPastDeadline is returned for a blocker whose deadline has come.
	ErrPastDeadline = errors.New("answer: the blocker's deadline has passed")
	// ErrNoSigner is returned by Answer on a service without a signing key.
	ErrNoSigner = errors.New("answer: this broker has no key to sign answers with")
)

// ServiceOptions configure NewService.
type ServiceOptions struct {
	// Clock gives the time answers are given at. Nil means time.Now.
	Clock func() time.Time
}

// Service records the answers to blockers and reads them back: the one
// broker-side way to answer a blocker, for the board, the admin API and
// the manager agents' answer tool alike. It signs with the broker's key,
// decides from the customer's log as of its head and appends right after it
// (views.Runner.Append), so brokers sharing a log record at most one answer
// per blocker. It knows no transport, and is safe for concurrent use.
type Service struct {
	keys   blocker.Keys
	signer *Signer // nil: Answer refuses
	clock  func() time.Time
	logs   *logs
}

// NewService returns a Service on store, sealing and opening with keys and
// signing with signer. A nil signer gives a service that reads answers but
// records none (ErrNoSigner).
func NewService(store eventlog.Store, keys blocker.Keys, signer *Signer, opts ServiceOptions) *Service {
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Service{keys: keys, signer: signer, clock: clock, logs: newLogs(store)}
}

// Given is an answer someone gives to a blocker of customer Customer: the
// option chosen or the text written, the reason for it, who gives it and how
// they signed in, and how long it holds (zero: DefaultTTL). The caller has
// checked who they are; the service checks they may answer the blocker's
// level.
type Given struct {
	Customer  eventlog.CustomerID
	BlockerID string
	Option    string
	Text      string
	Reason    string
	By        Answerer
	SignIn    SignIn
	TTL       time.Duration
	// Authorize, when set, decides who answers from the blocker itself,
	// as the broker recorded it, such as whether a manager agent's
	// delegation covers it. It is called within the decision that records
	// the answer, before the blocker's answer or deadline is looked at,
	// and returns the answerer, which takes the place of By, or an error,
	// which Answer returns as it is, recording nothing. The answerer is
	// still held to the level limits.
	Authorize func(ctx context.Context, b blocker.Blocker) (Answerer, error)
}

// Answer signs g and records it in the blocker's customer's log, and
// returns the signed answer. It refuses, recording nothing, a blocker the
// log does not hold (ErrNoBlocker), one g.Authorize refuses (its error),
// one already answered (ErrAnswered), one whose deadline has come
// (ErrPastDeadline), and an answer Sign refuses (ErrInvalid,
// ErrNotAllowed).
func (s *Service) Answer(ctx context.Context, g Given) (Answer, error) {
	if s.signer == nil {
		return Answer{}, ErrNoSigner
	}
	var out Answer
	err := s.logs.append(ctx, g.Customer, func(v *blocker.View) ([]eventlog.Event, error) {
		now := s.clock()
		st, ok := v.Blocker(g.BlockerID)
		if !ok {
			return nil, refusal{ErrNoBlocker}
		}
		b, err := s.openBlocker(ctx, g.Customer, st.Seq)
		if err != nil {
			return nil, err
		}
		by := g.By
		if g.Authorize != nil {
			if by, err = g.Authorize(ctx, b); err != nil {
				return nil, refusal{err}
			}
		}
		switch {
		case st.AnswerSeq != 0:
			return nil, refusal{ErrAnswered}
		case !st.Deadline.IsZero() && !now.Before(st.Deadline):
			return nil, refusal{fmt.Errorf("%w: at %s", ErrPastDeadline, formatTime(st.Deadline))}
		}
		a, err := s.signer.Sign(Request{
			Blocker: b, Option: g.Option, Text: g.Text, By: by, SignIn: g.SignIn, TTL: g.TTL,
		}, now)
		if err != nil {
			return nil, refusal{err}
		}
		e, err := Record(ctx, s.keys, a, g.Reason)
		if errors.Is(err, ErrInvalid) {
			return nil, refusal{err}
		}
		if err != nil {
			return nil, err
		}
		out = a
		return []eventlog.Event{e}, nil
	})
	if err != nil {
		return Answer{}, err
	}
	return out, nil
}

// openBlocker opens the blocker raised by customer c's event at seq.
func (s *Service) openBlocker(ctx context.Context, c eventlog.CustomerID, seq uint64) (blocker.Blocker, error) {
	e, err := s.logs.event(ctx, c, seq)
	if err != nil {
		return blocker.Blocker{}, err
	}
	b, err := blocker.Open(ctx, s.keys, c, e)
	if err != nil {
		return blocker.Blocker{}, fmt.Errorf("answer: %w", err)
	}
	return b, nil
}
