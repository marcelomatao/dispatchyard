package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// ruleCalls are the commands of `dispatchyard rules`.
var ruleCalls = []call{
	{name: "rules list", summary: "list a customer's rules: in force, waiting for a person, and stopped", flags: rulesListFlags},
	{name: "rules show", summary: "show what each version of one rule says", args: []string{"ID"}, flags: rulesShowFlags},
	{name: "rules propose", summary: "propose the rules of a rule file (- is stdin); they answer nothing until confirmed", args: []string{"FILE"}, flags: rulesProposeFlags},
	{name: "rules confirm", summary: "put the version that waits in force, as yourself (operators only)", args: []string{"ID"},
		flags: decideFlags("Confirmed", adminv1.AdminServiceClient.ConfirmRule)},
	{name: "rules reject", summary: "drop the version that waits", args: []string{"ID"},
		flags: decideFlags("Rejected", adminv1.AdminServiceClient.RejectRule)},
	{name: "rules rollback", summary: "put the version before the last one back in force (operators only)", args: []string{"ID"},
		flags: decideFlags("Rolled back", adminv1.AdminServiceClient.RollBackRule)},
	{name: "rules remove", summary: "end the rule that is in force or stopped", args: []string{"ID"},
		flags: decideFlags("Removed", adminv1.AdminServiceClient.RemoveRule)},
}

// allRules reads every page of a customer's rules.
func allRules(ctx context.Context, c *connFlags) (*adminv1.ListRulesResponse, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.close()
	customer, err := c.customerFor(ctx, conn)
	if err != nil {
		return nil, err
	}
	all := new(adminv1.ListRulesResponse)
	return all, allPages(func(token string) (string, error) {
		resp, err := conn.client.ListRules(ctx, &adminv1.ListRulesRequest{CustomerId: customer, PageToken: token})
		if err != nil {
			return "", conn.describe(err)
		}
		all.Rules = append(all.Rules, resp.GetRules()...)
		return resp.GetNextPageToken(), nil
	})
}

// ruleStates are the versions of r with the state each is in, the ones that
// answer or may come to first.
func ruleStates(r *adminv1.Rule) []struct {
	state string
	v     *adminv1.RuleVersion
} {
	return []struct {
		state string
		v     *adminv1.RuleVersion
	}{{"in force", r.GetInForce()}, {"waiting", r.GetWaiting()}, {"stopped", r.GetStopped()}}
}

func rulesListFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		all, err := allRules(ctx, c)
		if err != nil {
			return err
		}
		if c.json {
			return writeJSON(stdout, all)
		}
		tab := newTable(stdout, "ID", "VERSION", "STATE", "KIND", "REPO", "ANSWER")
		for _, r := range all.GetRules() {
			for _, s := range ruleStates(r) {
				if s.v != nil {
					tab.row(r.GetId(), strconv.Itoa(int(s.v.GetVersion())), s.state, s.v.GetRule().GetKind(), s.v.GetRule().GetRepo(), ruleAnswer(s.v.GetRule()))
				}
			}
		}
		return tab.flush()
	}
}

// ruleAnswer is what a rule answers, in a few words.
func ruleAnswer(r *adminv1.RuleText) string {
	if p := r.GetPolicy(); p != nil {
		return "by its " + p.GetLanguage() + " policy"
	}
	return r.GetAnswer()
}

func rulesShowFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		all, err := allRules(ctx, c)
		if err != nil {
			return err
		}
		for _, r := range all.GetRules() {
			switch {
			case r.GetId() != args[0]:
			case c.json:
				return writeJSON(stdout, r)
			default:
				return printRule(stdout, r)
			}
		}
		return fmt.Errorf("no rule %s", cleanLine(args[0]))
	}
}

// printRule prints a rule's versions for a person to read, every text of them
// cleaned.
func printRule(w io.Writer, r *adminv1.Rule) error {
	var s strings.Builder
	printf(&s, "Rule %s\n", cleanLine(r.GetId()))
	for _, st := range append(ruleStates(r), struct {
		state string
		v     *adminv1.RuleVersion
	}{"before it", r.GetBefore()}) {
		if st.v == nil {
			continue
		}
		text := st.v.GetRule()
		printf(&s, "\nVersion %d, %s:\n", st.v.GetVersion(), st.state)
		fields := newTable(&s, "  Kind", text.GetKind())
		fields.row("  Repository", text.GetRepo())
		fields.row("  Options", strings.Join(text.GetOptions(), ", "))
		fields.row("  Answer", ruleAnswer(text))
		if text.GetReason() != "" {
			fields.row("  Reason", text.GetReason())
		}
		by := st.v.GetProposedBy()
		if by == "" {
			by = "the broker, from the answers to " + strings.Join(st.v.GetFromBlockerIds(), ", ")
		}
		fields.row("  Proposed", timeText(st.v.GetProposeTime())+" by "+by)
		if st.v.GetConfirmTime() != nil {
			fields.row("  Confirmed", timeText(st.v.GetConfirmTime())+" by "+st.v.GetConfirmedBy())
			fields.row("  Overruled", strconv.Itoa(int(st.v.GetOverruledAnswers())))
		}
		if err := fields.flush(); err != nil {
			return err
		}
		if p := text.GetPolicy(); p != nil {
			s.WriteString("  Policy:\n")
			writeIndented(&s, "    ", p.GetText())
		}
	}
	_, err := io.WriteString(w, s.String())
	return err
}

func rulesProposeFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		req, err := readRules(args[0])
		if err != nil {
			return err
		}
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		if req.CustomerId, err = c.customerFor(ctx, conn); err != nil {
			return err
		}
		resp, err := conn.client.ProposeRules(ctx, req)
		if err != nil {
			return conn.describe(err)
		}
		if c.json {
			return writeJSON(stdout, resp)
		}
		printf(stdout, "%d of %d rules now wait to be confirmed: see them with dispatchyard rules list.\n", resp.GetProposed(), len(req.GetRules()))
		return nil
	}
}

// readRules reads the rule file at path, or stdin for "-", as the board does.
func readRules(path string) (*adminv1.ProposeRulesRequest, error) {
	in := io.ReadCloser(os.Stdin)
	if path != "-" {
		var err error
		if in, err = os.Open(path); err != nil { //nolint:gosec // the file its caller names
			return nil, err
		}
		defer func() { _ = in.Close() }()
	}
	b, err := io.ReadAll(io.LimitReader(in, rules.MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	rs, err := rules.ParseFile(b)
	if err != nil {
		return nil, err
	}
	req := new(adminv1.ProposeRulesRequest)
	for _, r := range rs {
		text := &adminv1.RuleText{Kind: r.Kind, Repo: r.Repo, Options: r.Options, Answer: r.Answer, Reason: r.Reason}
		if r.Policy != nil {
			text.Policy = &adminv1.RulePolicy{Language: r.Policy.Language, Text: r.Policy.Text}
		}
		req.Rules = append(req.Rules, text)
	}
	return req, nil
}
