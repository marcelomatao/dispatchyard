package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// blockerCalls are the commands of `dispatchyard blockers`.
var blockerCalls = []call{
	{name: "blockers list", summary: "list a customer's blockers, the soonest deadline first", flags: blockersListFlags},
	{name: "blockers show", summary: "show one blocker, its question and its answer", args: []string{"ID"}, flags: blockersShowFlags},
	answerCall,
	overruleCall,
}

// blockerStates are the --state values, by name.
var blockerStates = map[string]adminv1.BlockerState{
	"open":          adminv1.BlockerState_BLOCKER_STATE_OPEN,
	"answered":      adminv1.BlockerState_BLOCKER_STATE_ANSWERED,
	"past-deadline": adminv1.BlockerState_BLOCKER_STATE_PAST_DEADLINE,
}

func blockersListFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	levels := fs.String("level", "", "only blockers at these `levels`, such as C,D (default: every level)")
	states := fs.String("state", "open", "only blockers in these `states`: open, answered, past-deadline, or all")
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		req := new(adminv1.ListBlockersRequest)
		var err error
		if req.Levels, err = parseLevels(*levels); err != nil {
			return err
		}
		if req.States, err = parseStates(*states); err != nil {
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
		all := new(adminv1.ListBlockersResponse)
		err = allPages(func(token string) (string, error) {
			req.PageToken = token
			resp, err := conn.client.ListBlockers(ctx, req)
			if err != nil {
				return "", conn.describe(err)
			}
			all.Blockers = append(all.Blockers, resp.GetBlockers()...)
			return resp.GetNextPageToken(), nil
		})
		if err != nil {
			return err
		}
		if c.json {
			return writeJSON(stdout, all)
		}
		tab := newTable(stdout, "ID", "LEVEL", "STATE", "AGENT", "RAISED", "DEADLINE")
		for _, b := range all.GetBlockers() {
			tab.row(b.GetId(), levelName(b.GetLevel()), stateName(b.GetState()), b.GetAgent(),
				timeText(b.GetRaiseTime()), timeText(b.GetDeadlineTime()))
		}
		return tab.flush()
	}
}

func blockersShowFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		customer, err := c.customerFor(ctx, conn)
		if err != nil {
			return err
		}
		b, err := conn.client.GetBlocker(ctx, &adminv1.GetBlockerRequest{CustomerId: customer, BlockerId: args[0]})
		if err != nil {
			return conn.describe(err)
		}
		if c.json {
			return writeJSON(stdout, b)
		}
		return printBlocker(stdout, b)
	}
}

// printBlocker prints a blocker for a person to read, every field of it
// that an agent wrote cleaned.
func printBlocker(w io.Writer, b *adminv1.Blocker) error {
	var s strings.Builder
	fields := newTable(&s, "Blocker", b.GetId())
	fields.row("Agent", b.GetAgent())
	fields.row("Session", b.GetSessionId())
	fields.row("Level", levelName(b.GetLevel()))
	fields.row("State", stateName(b.GetState()))
	fields.row("Raised", timeText(b.GetRaiseTime()))
	fields.row("Deadline", timeText(b.GetDeadlineTime()))
	fields.row("Holds up", b.GetHoldsUp())
	if b.GetKind() != "" {
		fields.row("Kind", b.GetKind())
	}
	if b.GetRepo() != "" {
		fields.row("Repository", b.GetRepo())
	}
	if err := fields.flush(); err != nil {
		return err
	}
	s.WriteString("\nQuestion:\n")
	writeIndented(&s, "  ", b.GetQuestion())
	if len(b.GetOptions()) > 0 {
		s.WriteString("\nOptions:\n")
		for i, o := range b.GetOptions() {
			fmt.Fprintf(&s, "  %d  %s\n", i+1, cleanLine(o))
		}
	}
	if len(b.GetEvidence()) > 0 {
		s.WriteString("\nEvidence:\n")
		for _, e := range b.GetEvidence() {
			fmt.Fprintf(&s, "  %s  %s\n", timeText(e.GetSeenTime()), cleanLine(e.GetSource()))
			writeIndented(&s, "    ", e.GetText())
		}
	}
	if a := b.GetAnswer(); a != nil {
		s.WriteString("\nAnswer:\n")
		if err := printAnswer(&s, "  ", a); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, s.String())
	return err
}

// printAnswer prints a signed answer's fields, each line after indent.
func printAnswer(w io.Writer, indent string, a *adminv1.Answer) error {
	fields := newTable(w, indent+"Level", levelName(a.GetLevel()))
	if a.GetOption() != "" {
		fields.row(indent+"Option", a.GetOption())
	} else {
		fields.row(indent+"Text", a.GetText())
	}
	fields.row(indent+"By", fmt.Sprintf("%s (%s, signed in by %s at %s)", a.GetAnsweredBy(),
		a.GetAnswererKind(), a.GetSignInMethod(), timeText(a.GetSignInTime())))
	fields.row(indent+"Answered", timeText(a.GetAnswerTime()))
	fields.row(indent+"Expires", timeText(a.GetExpireTime()))
	fields.row(indent+"Key", a.GetKeyId())
	fields.row(indent+"Mark", answerMark(a))
	if a.GetReason() != "" {
		fields.row(indent+"Reason", a.GetReason())
	}
	return fields.flush()
}

// writeIndented writes text, cleaned, one line after another, each after
// indent.
func writeIndented(s *strings.Builder, indent, text string) {
	for line := range strings.SplitSeq(cleanBlock(text), "\n") {
		s.WriteString(strings.TrimRight(indent+line, " ") + "\n")
	}
}

// parseLevels parses --level: levels A to D, separated by commas.
func parseLevels(s string) ([]adminv1.Level, error) {
	if s == "" {
		return nil, nil
	}
	var out []adminv1.Level
	for name := range strings.SplitSeq(s, ",") {
		l, ok := adminv1.Level_value["LEVEL_"+name]
		if !ok || len(name) != 1 {
			return nil, usageErrorf("--level: %q is not a level: give A, B, C or D", name)
		}
		out = append(out, adminv1.Level(l))
	}
	return out, nil
}

// parseStates parses --state: states separated by commas, or all.
func parseStates(s string) ([]adminv1.BlockerState, error) {
	if s == "all" {
		return nil, nil
	}
	var out []adminv1.BlockerState
	for name := range strings.SplitSeq(s, ",") {
		st, ok := blockerStates[name]
		if !ok {
			return nil, usageErrorf("--state: %q is not a state: give open, answered, past-deadline or all", name)
		}
		out = append(out, st)
	}
	return out, nil
}

// levelName returns a level's letter.
func levelName(l adminv1.Level) string {
	if l == adminv1.Level_LEVEL_UNSPECIFIED {
		return "-"
	}
	return strings.TrimPrefix(l.String(), "LEVEL_")
}

// stateName returns a state as --state names it.
func stateName(st adminv1.BlockerState) string {
	for name, v := range blockerStates {
		if v == st {
			return name
		}
	}
	return strconv.Itoa(int(st))
}

// timeText returns a time in the local zone, or "-" when it is not set.
func timeText(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return "-"
	}
	return ts.AsTime().Local().Format(time.DateTime)
}
