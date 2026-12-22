package dispatchyard

import (
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"strings"
)

// Change is the size of the change a step made, from the commits made
// under its lease: the agent's own claim. A nil count is unknown.
type Change struct {
	Commits      *uint64 `json:"commits,omitempty"`
	LinesAdded   *uint64 `json:"lines_added,omitempty"`
	LinesRemoved *uint64 `json:"lines_removed,omitempty"`
	Files        *uint64 `json:"files,omitempty"`
}

// git runs git in dir and returns what it printed, or false if it failed.
func git(ctx context.Context, dir string, args ...string) (string, bool) {
	// dir is -C's value; every other argument is this file's own or a
	// commit id checked to be hex.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // see above
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return strings.TrimSpace(out.String()), true
}

// head returns the commit dir's working copy is on, or "" if it has none.
func head(ctx context.Context, dir string) string {
	h, ok := git(ctx, dir, "rev-parse", "--verify", "HEAD")
	if !ok || h == "" || strings.Trim(h, "0123456789abcdef") != "" {
		return ""
	}
	return h
}

// changeSince reads from git the change made in dir by the commits since
// base: how many, the lines they added and removed, and the files they
// touched. It returns nil when nothing can be counted (no base, or a
// history that no longer holds base), and leaves out each count it cannot
// read, such as the lines of a binary file.
func changeSince(ctx context.Context, dir, base string) *Change {
	if base == "" {
		return nil
	}
	if _, ok := git(ctx, dir, "merge-base", "--is-ancestor", base, "HEAD"); !ok {
		return nil
	}
	var c Change
	if n, ok := git(ctx, dir, "rev-list", "--count", base+"..HEAD"); ok {
		c.Commits = parseCount(n)
	}
	stat, ok := git(ctx, dir, "diff", "--numstat", "--no-renames", base, "HEAD")
	if !ok {
		return &c
	}
	var added, removed, files uint64
	linesKnown := true
	for line := range strings.Lines(stat) {
		f := strings.SplitN(strings.TrimSpace(line), "\t", 3)
		if len(f) != 3 {
			continue
		}
		files++
		a, r := parseCount(f[0]), parseCount(f[1])
		if a == nil || r == nil {
			linesKnown = false // a binary file, given as "-"
			continue
		}
		added, removed = added+*a, removed+*r
	}
	c.Files = &files
	if linesKnown {
		c.LinesAdded, c.LinesRemoved = &added, &removed
	}
	return &c
}

func parseCount(s string) *uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}
