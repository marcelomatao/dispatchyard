package judgment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
)

const (
	// digestTimeout bounds one digest, model calls included.
	digestTimeout = 10 * time.Minute
	// maxFromAgent is the most the agent may send for one digest: its asks
	// hold the notes, the rules and the questions again.
	maxFromAgent = 16 << 20
	// maxTokens is the most the plugin lets a model write.
	maxTokens = 32_000
	// maxReasonLen is the longest reason taken from the agent, in bytes.
	maxReasonLen = 2000
)

// ErrProposal is returned for what the agent sends that breaks the
// protocol: nothing it proposed with it is recorded.
var ErrProposal = errors.New("judgment: the agent broke the protocol")

// Runner starts the judgment agent, calls talk with its standard input and
// output, and ends it.
type Runner func(ctx context.Context, talk func(in io.Writer, out io.Reader) error) error

// Command returns the Runner that runs argv, this program's command for the
// agent, with nothing of the broker's environment.
func Command(argv ...string) Runner {
	return func(ctx context.Context, talk func(io.Writer, io.Reader) error) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		said := &firstBytes{left: 4 << 10}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the broker's own program
		cmd.Env, cmd.Dir, cmd.Stderr, cmd.WaitDelay = []string{"GOMAXPROCS=2"}, "/", said, 5*time.Second
		in, err := cmd.StdinPipe()
		if err != nil {
			return fmt.Errorf("judgment: start the agent: %w", err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("judgment: start the agent: %w", err)
		}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("judgment: start the agent: %w", err)
		}
		talked := talk(in, out)
		_ = in.Close()
		if talked != nil {
			// What it had to say, if it ended by itself, says more.
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			cancel()
		}
		if err := cmd.Wait(); err != nil && len(said.b) > 0 {
			return errors.Join(talked, fmt.Errorf("judgment: the agent: %w: %q", err, said.b))
		} else if err != nil && talked == nil {
			return fmt.Errorf("judgment: the agent: %w", err)
		}
		return talked
	}
}

// firstBytes keeps the first left bytes written to it.
type firstBytes struct {
	b    []byte
	left int
}

func (f *firstBytes) Write(p []byte) (int, error) {
	k := min(len(p), f.left)
	f.b, f.left = append(f.b, p[:k]...), f.left-k
	return len(p), nil
}

// session is one digest with the agent.
type session struct {
	judge    *Judge
	customer eventlog.CustomerID
	calls    []Call
	// providerOut is whether a call found the provider unavailable, or got
	// no answer in time.
	providerOut bool
}

// run has the agent judge d, makes the model calls it asks for, and returns
// its proposals once each is checked.
func (s *session) run(ctx context.Context, d agent.Digest) ([]agent.Proposal, error) {
	ctx, cancel := context.WithTimeout(ctx, digestTimeout)
	defer cancel()
	var proposals []agent.Proposal
	err := s.judge.opts.Agent(ctx, func(in io.Writer, out io.Reader) error {
		enc, dec := json.NewEncoder(in), json.NewDecoder(io.LimitReader(out, maxFromAgent))
		dec.DisallowUnknownFields()
		if err := enc.Encode(d); err != nil {
			return fmt.Errorf("judgment: send the digest: %w", err)
		}
		for {
			var m agent.Message
			if err := dec.Decode(&m); err != nil {
				return fmt.Errorf("%w: %w", ErrProposal, err)
			}
			switch {
			case m.Ask != nil && m.Proposals == nil && len(s.calls) < agent.MaxAsks:
				text, err := s.ask(ctx, *m.Ask)
				if err != nil {
					return err
				}
				if err := enc.Encode(agent.Reply{Text: text}); err != nil {
					return fmt.Errorf("judgment: send the model's answer: %w", err)
				}
			case m.Proposals != nil && m.Ask == nil:
				proposals = *m.Proposals
				return check(proposals, d)
			default:
				return fmt.Errorf("%w: it asked a model over %d times, or sent neither an ask nor its proposals", ErrProposal, agent.MaxAsks)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return proposals, nil
}

// check checks that each of ps answers its own question of d, with one of
// that question's options.
func check(ps []agent.Proposal, d agent.Digest) error {
	seen := make(map[int]bool)
	for _, p := range ps {
		switch {
		case p.N < 1 || p.N > len(d.Questions) || seen[p.N]:
			return fmt.Errorf("%w: a proposal for question %d of %d, or a second one", ErrProposal, p.N, len(d.Questions))
		case p.Option < 1 || p.Option > len(d.Questions[p.N-1].Options):
			return fmt.Errorf("%w: option %d of question %d, which offers %d", ErrProposal, p.Option, p.N, len(d.Questions[p.N-1].Options))
		case len(p.Reason) > maxReasonLen:
			return fmt.Errorf("%w: a reason of %d bytes", ErrProposal, len(p.Reason))
		}
		seen[p.N] = true
	}
	return nil
}

// ask makes the call a asks for: for this session's customer, with the
// account and model of the Judge's options, whatever the agent sent. A model
// that did not finish says nothing.
func (s *session) ask(ctx context.Context, a agent.Ask) (string, error) {
	m := s.judge.opts.Small
	if a.Top {
		m = s.judge.opts.Top
	}
	if m == (Model{}) || a.MaxOutputTokens == 0 {
		return "", fmt.Errorf("%w: it asked for a model there is not, or for no tokens", ErrProposal)
	}
	call := Call{Account: m.Account, Model: m.Name, Outcome: Failed}
	r, err := s.judge.models.Complete(ctx, &modelaccountv1.CompleteRequest{
		Customer: string(s.customer), Account: m.Account, Model: m.Name,
		Instructions: a.Instructions, Input: a.Input, Schema: a.Schema, MaxOutputTokens: min(a.MaxOutputTokens, maxTokens),
	})
	if err != nil {
		s.calls = append(s.calls, call)
		s.providerOut = slices.Contains([]codes.Code{codes.Unavailable, codes.DeadlineExceeded}, status.Code(err))
		return "", fmt.Errorf("judgment: call %s with account %s: %w", m.Name, m.Account, err)
	}
	call.InputTokens, call.CachedInputTokens, call.OutputTokens = r.GetInputTokens(), r.GetCachedInputTokens(), r.GetOutputTokens()
	text := ""
	switch r.GetOutcome() {
	case modelaccountv1.CompleteResponse_OUTCOME_DONE:
		call.Outcome, text = Done, r.GetText()
	case modelaccountv1.CompleteResponse_OUTCOME_REFUSED:
		call.Outcome = Refused
	default:
		call.Outcome = Unfinished
	}
	s.calls = append(s.calls, call)
	return text, nil
}
