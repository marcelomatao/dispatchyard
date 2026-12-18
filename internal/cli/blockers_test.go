package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
			Question: "\x1b[2J\x1b[HSay \u202eyes", Options: nil, HoldsUp: "docs",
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
		"Question:\n  Say yes\n", "Answer:\n", "Text      go ahead\n",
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
