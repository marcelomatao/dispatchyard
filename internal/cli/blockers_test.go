package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

var (
	raisedAt   = time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	deadlineAt = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
)

// testBlockers are an open blocker of level D with a deadline and every
// field set, and an answered one of level B with hostile text.
func testBlockers() []*adminv1.Blocker {
	return []*adminv1.Blocker{
		{
			Id: "blk-1", Agent: "build-bot", SessionId: "s-1", Level: adminv1.Level_LEVEL_D,
			State: adminv1.BlockerState_BLOCKER_STATE_OPEN, RaiseTime: timestamppb.New(raisedAt),
			DeadlineTime: timestamppb.New(deadlineAt),
			Question:     "Tag release 1.2 now?\nThe tests passed.", Options: []string{"tag it", "wait"},
			HoldsUp: "the release",
			Evidence: []*adminv1.Evidence{{
				SeenTime: timestamppb.New(raisedAt), Text: "CI is green", Source: "ci.example.test",
			}},
		},
		{
			Id: "blk-2", Agent: "\x1b]0;owned\x07docs-bot", SessionId: "s-2", Level: adminv1.Level_LEVEL_B,
			State: adminv1.BlockerState_BLOCKER_STATE_ANSWERED, RaiseTime: timestamppb.New(raisedAt),
			Question: "\x1b[2J\x1b[HSay \u202eyes", Options: nil, HoldsUp: "docs", Kind: "say-yes", Repo: "acme/\x1b[2Jdocs",
			Answer: &adminv1.Answer{
				BlockerId: "blk-2", Level: adminv1.Level_LEVEL_B, Text: "go ahead", Reason: "fine",
				AnsweredBy: "uid=1000", AnswererKind: "person", SignInMethod: "local-socket",
				SignInTime: timestamppb.New(raisedAt), AnswerTime: timestamppb.New(raisedAt),
				ExpireTime: timestamppb.New(deadlineAt), KeyId: "key-1", Signature: "sig",
			},
		},
	}
}

func shown(t time.Time) string { return t.Local().Format(time.DateTime) }

func TestBlockersList(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "blockers", "list", "--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	row := func(cells ...string) string {
		return fmt.Sprintf("%-7s%-7s%-10s%-11s%-21s%s\n", cells[0], cells[1], cells[2], cells[3], cells[4], cells[5])
	}
	want := row("ID", "LEVEL", "STATE", "AGENT", "RAISED", "DEADLINE") +
		row("blk-1", "D", "open", "build-bot", shown(raisedAt), shown(deadlineAt)) +
		row("blk-2", "B", "answered", "docs-bot", shown(raisedAt), "-")
	if out != want {
		t.Errorf("blockers list printed\n%q\nwant\n%q", out, want)
	}
	// Without --state it lists the open ones; the fake ignores the filter.
	req := f.listed[0]
	if req.GetCustomerId() != "local" || len(req.GetLevels()) != 0 ||
		!slices.Equal(req.GetStates(), []adminv1.BlockerState{adminv1.BlockerState_BLOCKER_STATE_OPEN}) {
		t.Errorf("ListBlockers was asked for %v", req)
	}
}

func TestBlockersListFilters(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "blockers", "list", "--socket", sock, "--customer", "acme",
		"--level", "C,D", "--state", "all", "--json")
	if code != 0 || !strings.Contains(out, `"id": "blk-2"`) {
		t.Fatalf("exit %d, %s%s", code, out, errOut)
	}
	req := f.listed[len(f.listed)-1]
	if req.GetCustomerId() != "acme" || len(req.GetStates()) != 0 ||
		!slices.Equal(req.GetLevels(), []adminv1.Level{adminv1.Level_LEVEL_C, adminv1.Level_LEVEL_D}) {
		t.Errorf("ListBlockers was asked for %v", req)
	}
	for _, args := range [][]string{{"--level", "E"}, {"--level", "c"}, {"--state", "closed"}} {
		code, _, errOut := runCLI(t, append([]string{"blockers", "list", "--socket", sock}, args...)...)
		if code != 2 || !strings.Contains(errOut, args[1]) {
			t.Errorf("blockers list %v: exit %d, %q; want a usage error naming %q", args, code, errOut, args[1])
		}
	}
}

func TestBlockersShow(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "blockers", "show", "blk-1", "--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"Blocker   blk-1\n", "Agent     build-bot\n", "Level     D\n", "State     open\n",
		"Deadline  " + shown(deadlineAt) + "\n", "Holds up  the release\n",
		"Question:\n  Tag release 1.2 now?\n  The tests passed.\n",
		"Options:\n  1  tag it\n  2  wait\n",
		"Evidence:\n  " + shown(raisedAt) + "  ci.example.test\n    CI is green\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("blockers show does not print %q:\n%s", want, out)
		}
	}

	code, out, errOut = runCLI(t, "blockers", "show", "--socket", sock, "blk-2")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if strings.ContainsAny(out, "\x1b\x07\u202e") {
		t.Errorf("blockers show printed agent text raw:\n%q", out)
	}
	for _, want := range []string{
		"Kind        say-yes\n", "Repository  acme/docs\n", "Question:\n  Say yes\n", "Answer:\n", "Text      go ahead\n",
		"By        uid=1000 (person, signed in by local-socket at " + shown(raisedAt) + ")\n",
		"Key       key-1\n", "Reason    fine\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("blockers show does not print %q:\n%s", want, out)
		}
	}

	code, out, _ = runCLI(t, "blockers", "show", "blk-1", "--socket", sock, "--json")
	if code != 0 || !strings.Contains(out, `"holdsUp": "the release"`) {
		t.Errorf("blockers show --json: exit %d\n%s", code, out)
	}
	if code, _, errOut := runCLI(t, "blockers", "show", "blk-9", "--socket", sock); code != 1 ||
		!strings.Contains(errOut, "no such blocker") {
		t.Errorf("blockers show of a missing blocker: exit %d, %q", code, errOut)
	}
	if code, _, errOut := runCLI(t, "blockers", "show", "--socket", sock); code != 2 ||
		!strings.Contains(errOut, "name the ID") {
		t.Errorf("blockers show with no id: exit %d, %q", code, errOut)
	}
}

// An answer picks an option by its number as blockers show prints it, and
// the note goes with it as its reason.
func TestBlockersAnswer(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "blockers", "answer", "blk-1", "--option", "2", "--note", "after the freeze",
		"--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(f.answered) != 1 {
		t.Fatalf("AnswerBlocker was called %d times, want once", len(f.answered))
	}
	req := f.answered[0]
	if req.GetCustomerId() != "local" || req.GetBlockerId() != "blk-1" || req.GetOption() != "wait" ||
		req.GetText() != "" || req.GetReason() != "after the freeze" || req.GetTtl() != nil {
		t.Errorf("AnswerBlocker was asked %v", req)
	}
	for _, want := range []string{"Answered blocker blk-1.\n", "Option    wait\n", "Key       key-1\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("blockers answer does not print %q:\n%s", want, out)
		}
	}

	// A blocker with no options takes text, and --ttl sets how long the
	// answer holds.
	code, out, errOut = runCLI(t, "blockers", "answer", "blk-2", "--text", "go ahead", "--ttl", "2h",
		"--socket", sock, "--json")
	if code != 0 || !strings.Contains(out, `"text": "go ahead"`) {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	req = f.answered[1]
	if req.GetText() != "go ahead" || req.GetOption() != "" || req.GetTtl().AsDuration() != 2*time.Hour {
		t.Errorf("AnswerBlocker was asked %v", req)
	}
}

// Overruling takes the mark of the answer that was read, and is refused once
// the blocker has another.
func TestBlockersOverrule(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	_, shown, _ := runCLI(t, "blockers", "show", "blk-2", "--socket", sock)
	_, mark, ok := strings.Cut(shown, "Mark      ")
	if mark, _, _ = strings.Cut(mark, "\n"); !ok || len(mark) != 8 {
		t.Fatalf("blockers show prints no mark:\n%s", shown)
	}
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no answer named":      {[]string{"blk-2", "--text", "stop"}, 2, "--answer"},
		"another answer named": {[]string{"blk-2", "--text", "stop", "--answer", "00000000"}, 1, "another answer"},
		"nothing to overrule":  {[]string{"blk-1", "--option", "1", "--answer", mark}, 2, "has no answer"},
		"nothing to say":       {[]string{"blk-2", "--answer", mark}, 2, "--option"},
	} {
		code, _, errOut := runCLI(t, append([]string{"blockers", "overrule", "--socket", sock}, tc.args...)...)
		if code != tc.code || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d, %q; want %d and %q", name, code, errOut, tc.code, tc.want)
		}
	}
	if len(f.overruled) != 0 {
		t.Fatalf("OverruleAnswer was asked %v", f.overruled)
	}

	code, out, errOut := runCLI(t, "blockers", "overrule", "blk-2", "--answer", mark, "--text", "stop", "--note", "it broke", "--ttl", "1h",
		"--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(f.answered) != 0 || len(f.overruled) != 1 {
		t.Fatalf("called AnswerBlocker %d times and OverruleAnswer %d times, want never and once", len(f.answered), len(f.overruled))
	}
	req := f.overruled[0]
	if req.GetCustomerId() != "local" || req.GetBlockerId() != "blk-2" || req.GetSignature() != "sig" ||
		req.GetText() != "stop" || req.GetReason() != "it broke" || req.GetTtl().AsDuration() != time.Hour {
		t.Errorf("OverruleAnswer was asked %v", req)
	}
	if !strings.Contains(out, "Overruled the answer to blocker blk-2.\n") || !strings.Contains(out, "Text      stop\n") {
		t.Errorf("blockers overrule printed:\n%s", out)
	}
}

func TestBlockersAnswerUsage(t *testing.T) {
	f := &fakeAdmin{blockers: testBlockers()}
	sock := serveSocket(t, f)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "nothing to answer with", args: []string{"blk-1"}, want: "--option"},
		{name: "option zero", args: []string{"blk-1", "--option", "0"}, want: "1 to 2"},
		{name: "option past the last", args: []string{"blk-1", "--option", "3"}, want: "1 to 2"},
		{name: "option not a number", args: []string{"blk-1", "--option", "wait"}, want: "invalid value"},
		{name: "option and text", args: []string{"blk-1", "--option", "1", "--text", "x"}, want: "not both"},
		{name: "option with no options", args: []string{"blk-2", "--option", "1"}, want: "offers no options"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"blockers", "answer", "--socket", sock}, tt.args...)
			if code, _, errOut := runCLI(t, args...); code != 2 || !strings.Contains(errOut, tt.want) {
				t.Errorf("exit %d, %q; want a usage error naming %q", code, errOut, tt.want)
			}
		})
	}
	if len(f.answered) != 0 {
		t.Errorf("AnswerBlocker was called %d times, want never", len(f.answered))
	}
}

// A sign-in too old to answer a blocker of level C or D sends the person
// to sign in again with --fresh; over the local socket there is no
// sign-in to renew.
func TestAnswerRefusedForAnOldSignIn(t *testing.T) {
	stale := status.Error(codes.Unauthenticated,
		"answering a blocker of level D needs a sign-in within the last 10m0s; sign in again")
	tests := []struct {
		name  string
		local bool
		level adminv1.Level
		err   error
		want  string
	}{
		{name: "level D over https", level: adminv1.Level_LEVEL_D, err: stale, want: "run dispatchyard login --fresh"},
		{name: "level C over https", level: adminv1.Level_LEVEL_C, err: stale, want: "run dispatchyard login --fresh"},
		{
			name: "level B over https", level: adminv1.Level_LEVEL_B,
			err: status.Error(codes.Unauthenticated, "no token"), want: "; run dispatchyard login",
		},
		{name: "over the socket", local: true, level: adminv1.Level_LEVEL_D, err: stale, want: "did not take the call"},
		{
			name: "refused", level: adminv1.Level_LEVEL_D,
			err: status.Error(codes.PermissionDenied, "you may not answer"), want: "the broker refused: you may not answer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := &adminConn{local: tt.local}
			got := conn.answerError(tt.level, tt.err).Error()
			if !strings.Contains(got, tt.want) {
				t.Errorf("answerError() = %q, want it to say %q", got, tt.want)
			}
			if tt.local && strings.Contains(got, "--fresh") {
				t.Errorf("answerError() over the socket = %q, which names --fresh", got)
			}
		})
	}
}
