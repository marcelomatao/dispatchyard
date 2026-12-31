package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

func (f *fakeAdmin) ListLearnedValues(ctx context.Context, req *adminv1.ListLearnedValuesRequest) (*adminv1.ListLearnedValuesResponse, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	return onePage(f.learned, req.GetPageToken(), func(page []*adminv1.LearnedValue, next string) *adminv1.ListLearnedValuesResponse {
		return &adminv1.ListLearnedValuesResponse{Values: page, NextPageToken: next}
	})
}

func (f *fakeAdmin) RollBackLearnedValue(ctx context.Context, req *adminv1.RollBackLearnedValueRequest) (*adminv1.RollBackLearnedValueResponse, error) {
	f.mu.Lock()
	f.rolledBack = req
	f.mu.Unlock()
	return &adminv1.RollBackLearnedValueResponse{}, f.record(ctx, req.GetCustomerId())
}

func TestLearnedList(t *testing.T) {
	sock := serveSocket(t, &fakeAdmin{learned: []*adminv1.LearnedValue{
		{Loop: "sizes", Of: []string{"acme/shop", "render"}, Used: true, Now: &adminv1.LearnedVersion{Version: 3, Value: "2 GiB", Runs: 21, Why: "its runs"}},
		{Loop: "quota", Of: []string{"claude/main"}, RolledBackBy: "adam@example.test"},
	}})
	code, out, errOut := runCLI(t, "learned", "list", "--socket", sock)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 {
		t.Fatalf("learned list = %d, %q, %q", code, out, errOut)
	}
	for i, want := range []string{"LOOP OF VERSION USED RUNS VALUE WHY", "sizes acme/shop, render 3 yes 21 2 GiB its runs",
		"quota claude/main - no - none: rolled back by adam@example.test -"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); got != want {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}
}

func TestLearnedRollback(t *testing.T) {
	f := &fakeAdmin{}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "learned", "rollback", "--loop", "sizes", "--of", "acme/shop", "--of", "render", "--version", "3", "--socket", sock)
	if r := f.rolledBack; code != 0 || !strings.Contains(out, "version 3") || r.GetLoop() != "sizes" || r.GetVersion() != 3 || !slices.Equal(r.GetOf(), []string{"acme/shop", "render"}) {
		t.Errorf("learned rollback = %d, %q, %q; it asked for %v", code, out, errOut, r)
	}
	if code, _, errOut := runCLI(t, "learned", "rollback", "--loop", "sizes", "--socket", sock); code != 2 || !strings.Contains(errOut, "--version") {
		t.Errorf("learned rollback without a version = %d, %q", code, errOut)
	}
}
