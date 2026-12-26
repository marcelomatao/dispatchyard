package dispatchyard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// Level says who may answer a blocker: A a rule, B the judgment model, C a
// manager agent or a person, D only a person.
type Level string

// The levels.
const (
	LevelA Level = "A"
	LevelB Level = "B"
	LevelC Level = "C"
	LevelD Level = "D"
)

// RaiseBlockerInput asks for a decision the agent cannot make itself.
// Options, Evidence, Deadline, Kind and Repo may be left empty.
type RaiseBlockerInput struct {
	SessionID string
	Question  string
	Options   []string
	HoldsUp   string
	Evidence  []EvidenceInput
	Level     Level
	Deadline  time.Time // zero: none
	// Kind is a short name for this kind of question, in lower-case
	// letters, digits and -, the same each time it comes up. Repo is the
	// repository it is about, as RequestLeaseInput has it. A rule answers
	// only a blocker that has both. They need a broker with version 3 of
	// raise_blocker.
	Kind, Repo string
}

// EvidenceInput is one thing the agent saw that the question rests on.
// Source may be empty.
type EvidenceInput struct {
	SeenAt time.Time
	Text   string
	Source string
}

// Blocker is a blocker the agent raised: its id, what it raised, and the
// broker's copy of it, checked against what was raised. Every answer is
// checked against that copy. An agent that keeps it (it is plain data) can
// wait for the answer again after a restart.
type Blocker struct {
	ID     string
	Raised verify.Raised
	Copy   verify.Blocker
}

type raiseArgs struct {
	verify.Raised
	SessionID string  `json:"session_id"`
	Deadline  *string `json:"deadline,omitempty"`
	Kind      string  `json:"kind,omitempty"`
	Repo      string  `json:"repo,omitempty"`
}

type waitResult struct {
	BlockerID string          `json:"blocker_id"`
	State     string          `json:"state"`
	Answer    *verify.Answer  `json:"answer"`
	Blocker   *verify.Blocker `json:"blocker"`
}

// RaiseBlocker raises a blocker, then reads the broker's copy of it and
// checks the copy is what was raised (a *verify.Error otherwise). It is not
// made again after a dropped connection, which returns ErrConnectionLost:
// calling again raises another blocker. When the copy is refused, the
// returned Blocker still holds the id.
func (c *Client) RaiseBlocker(ctx context.Context, in RaiseBlockerInput) (Blocker, error) {
	b := Blocker{Raised: verify.Raised{
		Question: in.Question, Options: in.Options, HoldsUp: in.HoldsUp, Level: string(in.Level),
	}}
	for _, ev := range in.Evidence {
		b.Raised.Evidence = append(b.Raised.Evidence, verify.Evidence{
			SeenAt: ev.SeenAt.Format(time.RFC3339Nano), Text: ev.Text, Source: ev.Source,
		})
	}
	a := raiseArgs{Raised: b.Raised, SessionID: in.SessionID, Kind: in.Kind, Repo: in.Repo}
	if !in.Deadline.IsZero() {
		d := in.Deadline.Format(time.RFC3339Nano)
		a.Deadline = &d
	}
	var out struct {
		BlockerID string `json:"blocker_id"`
	}
	if _, err := c.call(ctx, "raise_blocker", a, nil, false, &out); err != nil {
		return Blocker{}, err
	}
	b.ID = out.BlockerID
	if _, err := c.readCopy(ctx, &b); err != nil {
		return b, err
	}
	return b, nil
}

// WaitForAnswer waits for the answer to b and returns it once it has passed
// every check against b's copy: signed by a trusted key, for b and the
// content raised, by an answerer who may answer its level, and not expired.
// An answer that fails a check is never returned; the error is a
// *verify.Error saying why. It returns ErrBlockerExpired when b's deadline
// passed with no answer. A dropped connection is reconnected and the wait
// asked again: the broker sends the one answer, the same each time.
//
// A Blocker with no copy, such as one kept from before a restart without
// it, has its copy read and checked against its Raised content first.
func (c *Client) WaitForAnswer(ctx context.Context, b Blocker) (verify.Verified, error) {
	var out waitResult
	var err error
	if b.Copy.Fingerprint == "" {
		if out, err = c.readCopy(ctx, &b); err != nil {
			return verify.Verified{}, err
		}
	}
	for {
		switch out.State {
		case "answered":
			if out.Answer == nil {
				return verify.Verified{}, fmt.Errorf("wait_for_answer %s: answered with no answer: %w", b.ID, ErrProtocol)
			}
			v, err := verify.Check(b.ID, b.Copy, *out.Answer, c.clock(), c.keys)
			if err != nil {
				return verify.Verified{}, fmt.Errorf("wait_for_answer %s: %w", b.ID, err)
			}
			return v, nil
		case "expired":
			return verify.Verified{}, ErrBlockerExpired
		case "pending", "":
		default:
			return verify.Verified{}, fmt.Errorf("wait_for_answer %s: state %q: %w", b.ID, out.State, ErrProtocol)
		}
		start := c.clock()
		if out, err = c.wait(ctx, b.ID, 0); err != nil {
			return verify.Verified{}, err
		}
		// A wait is a long poll; one that comes back pending at once is
		// not asked again at once.
		if out.State == "pending" && c.clock().Sub(start) < time.Second {
			if err := c.sleep(ctx, c.backoff.Initial); err != nil {
				return verify.Verified{}, err
			}
		}
	}
}

// readCopy reads the broker's copy of b and checks it is consistent and
// what was raised, and keeps it in b. It returns the call's result.
func (c *Client) readCopy(ctx context.Context, b *Blocker) (waitResult, error) {
	if b.Raised.Question == "" {
		return waitResult{}, errors.New("dispatchyard: a blocker with no copy needs what was raised to check one")
	}
	out, err := c.wait(ctx, b.ID, 1)
	if err != nil {
		return waitResult{}, err
	}
	if out.Blocker == nil {
		return waitResult{}, fmt.Errorf("wait_for_answer %s: no copy of the blocker: %w", b.ID, ErrProtocol)
	}
	if _, err := verify.CheckBlocker(b.ID, *out.Blocker); err != nil {
		return waitResult{}, fmt.Errorf("wait_for_answer %s: %w", b.ID, err)
	}
	if err := verify.CheckRaised(b.Raised, *out.Blocker); err != nil {
		return waitResult{}, fmt.Errorf("wait_for_answer %s: %w", b.ID, err)
	}
	b.Copy = *out.Blocker
	return out, nil
}

// wait calls wait_for_answer for blocker id, with version 2's output and a
// timeout when timeoutSeconds is not zero. It is made again after a dropped
// connection.
func (c *Client) wait(ctx context.Context, id string, timeoutSeconds int) (waitResult, error) {
	a := map[string]any{"blocker_id": id, "output_version": "v2"}
	if timeoutSeconds > 0 {
		a["timeout_seconds"] = timeoutSeconds
	}
	var out waitResult
	if _, err := c.call(ctx, "wait_for_answer", a, nil, true, &out); err != nil {
		return waitResult{}, err
	}
	if out.BlockerID != id {
		return waitResult{}, fmt.Errorf("wait_for_answer %s: the result is about %q: %w", id, out.BlockerID, ErrProtocol)
	}
	return out, nil
}
