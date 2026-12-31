package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

var answerCall = call{
	name: "blockers answer", summary: "answer a blocker as yourself, with one of its options or with text",
	args: []string{"ID"}, flags: blockersAnswerFlags,
}

var overruleCall = call{
	name: "blockers overrule", summary: "put your answer in place of the one a blocker has",
	args: []string{"ID"}, flags: blockersOverruleFlags,
}

func blockersAnswerFlags(fs *flag.FlagSet) callFunc {
	return answerFlags(fs, "Answered", nil, func(ctx context.Context, conn *adminConn, req *adminv1.AnswerBlockerRequest, _ *adminv1.Blocker) (*adminv1.Answer, error) {
		return conn.client.AnswerBlocker(ctx, req)
	})
}

func blockersOverruleFlags(fs *flag.FlagSet) callFunc {
	read := fs.String("answer", "", "the `mark` of the answer to overrule, as blockers show prints it")
	return answerFlags(fs, "Overruled the answer to", func(b *adminv1.Blocker) error {
		switch {
		case *read == "":
			return usageErrorf("name the answer you overrule with --answer, the mark that blockers show prints")
		case b != nil && b.GetAnswer() == nil:
			return usageErrorf("blocker %s has no answer to overrule", cleanLine(b.GetId()))
		case b != nil && answerMark(b.GetAnswer()) != *read:
			return fmt.Errorf("blocker %s has another answer than %s: read it with blockers show", cleanLine(b.GetId()), cleanLine(*read))
		}
		return nil
	}, func(ctx context.Context, conn *adminConn, req *adminv1.AnswerBlockerRequest, b *adminv1.Blocker) (*adminv1.Answer, error) {
		return conn.client.OverruleAnswer(ctx, &adminv1.OverruleAnswerRequest{
			CustomerId: req.GetCustomerId(), BlockerId: req.GetBlockerId(), Signature: b.GetAnswer().GetSignature(),
			Option: req.GetOption(), Text: req.GetText(), Reason: req.GetReason(), Ttl: req.GetTtl(),
		})
	})
}

// answerMark tells a blocker's answers apart, for a person to type.
func answerMark(a *adminv1.Answer) string {
	sum := sha256.Sum256([]byte(a.GetSignature()))
	return hex.EncodeToString(sum[:4])
}

// answerFlags is a command that sends an answer to a blocker with send, which
// also gets the blocker as it stands, and then says it did what done says.
// check, when given, refuses first with no blocker and then with the one there
// is.
func answerFlags(fs *flag.FlagSet, done string, check func(*adminv1.Blocker) error,
	send func(context.Context, *adminConn, *adminv1.AnswerBlockerRequest, *adminv1.Blocker) (*adminv1.Answer, error),
) callFunc {
	c := addConnFlags(fs, true)
	option := fs.Int("option", 0, "the `number` of the option to answer with, as blockers show lists them")
	text := fs.String("text", "", "the `text` to answer with, for a blocker that offers no options")
	note := fs.String("note", "", "why, kept sealed with the answer; it is not signed")
	ttl := fs.Duration("ttl", 0, "how long the answer holds (default: the broker's, a day; a week at most)")
	if check == nil {
		check = func(*adminv1.Blocker) error { return nil }
	}
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		if err := check(nil); err != nil {
			return err
		}
		optionSet := false
		fs.Visit(func(f *flag.Flag) { optionSet = optionSet || f.Name == "option" })
		switch {
		case optionSet && *text != "":
			return usageErrorf("answer with --option or --text, not both")
		case !optionSet && *text == "":
			return usageErrorf("answer with --option N, the number blockers show gives the option, or --text")
		}
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		req := &adminv1.AnswerBlockerRequest{BlockerId: args[0], Text: *text, Reason: *note}
		if req.CustomerId, err = c.customerFor(ctx, conn); err != nil {
			return err
		}
		if *ttl != 0 {
			req.Ttl = durationpb.New(*ttl)
		}
		b, err := conn.client.GetBlocker(ctx, &adminv1.GetBlockerRequest{CustomerId: req.CustomerId, BlockerId: args[0]})
		if err != nil {
			return conn.describe(err)
		}
		if err := check(b); err != nil {
			return err
		}
		if optionSet {
			opts := b.GetOptions()
			switch {
			case len(opts) == 0:
				return usageErrorf("blocker %s offers no options: answer with --text", cleanLine(args[0]))
			case *option < 1 || *option > len(opts):
				return usageErrorf("--option %d: blocker %s has options 1 to %d", *option, cleanLine(args[0]), len(opts))
			}
			req.Option = opts[*option-1]
		}
		a, err := send(ctx, conn, req, b)
		if err != nil {
			return conn.answerError(b.GetLevel(), err)
		}
		if c.json {
			return writeJSON(stdout, a)
		}
		printf(stdout, "%s blocker %s.\n", done, cleanLine(a.GetBlockerId()))
		return printAnswer(stdout, "", a)
	}
}

// answerError is describe for an answer to a blocker of level l: a
// sign-in the broker refuses for an answer of level C or D is most often
// one that is no longer fresh, so it says to sign in again with --fresh.
func (c *adminConn) answerError(l adminv1.Level, err error) error {
	if status.Code(err) != codes.Unauthenticated || c.local || l < adminv1.Level_LEVEL_C {
		return c.describe(err)
	}
	return fmt.Errorf("the broker did not take your sign-in: %s; answering a blocker of level %s needs "+
		"a recent sign-in: run dispatchyard login --fresh, then answer again",
		cleanLine(status.Convert(err).Message()), levelName(l))
}
