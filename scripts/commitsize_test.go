package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a throwaway git repository with this project's harness.conf, for
// running the commit size report against commits made at fixed dates.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir()}
	conf, err := os.ReadFile("../harness.conf")
	if err != nil {
		t.Fatal(err)
	}
	r.write("harness.conf", string(conf))
	r.git("2026-11-01T10:00:00Z", "init", "-q", "-b", "main")
	r.git("2026-11-01T10:00:00Z", "add", "-A")
	r.git("2026-11-01T10:00:00Z", "commit", "-q", "-m", "start")
	return r
}

func (r *repo) write(path, content string) {
	r.t.Helper()
	full := filepath.Join(r.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// lines returns n distinct lines, so every line counts as changed.
func lines(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(prefix)
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString(" ")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString("\n")
	}
	return b.String()
}

func (r *repo) git(date string, args ...string) string {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes the files and commits them at date, returning the new sha.
func (r *repo) commit(date string, files map[string]string) string {
	r.t.Helper()
	for p, c := range files {
		r.write(p, c)
	}
	r.git(date, "add", "-A")
	r.git(date, "commit", "-q", "-m", "change at "+date)
	return r.git(date, "rev-parse", "HEAD")
}

func (r *repo) report(args ...string) string {
	r.t.Helper()
	script, err := filepath.Abs("commit-size-report.sh")
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.CommandContext(r.t.Context(), "bash", append([]string{script}, args...)...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("commit-size-report.sh %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func wantRow(t *testing.T, out, row string) {
	t.Helper()
	if !strings.Contains(out, row) {
		t.Errorf("report has no row %q:\n%s", row, out)
	}
}

func TestReportCountsNonTestCodePerCommit(t *testing.T) {
	r := newRepo(t)
	r.commit("2026-12-02T10:00:00Z", map[string]string{"a/a.go": lines("a", 10)})
	r.commit("2026-12-03T10:00:00Z", map[string]string{
		"a/b.go": lines("b", 30), "a/b_test.go": lines("t", 500),
	})
	r.commit("2026-12-04T10:00:00Z", map[string]string{
		"c/c.go": lines("c", 250), "docs/guide.md": lines("d", 300),
	})
	// Outside the month: not counted.
	r.commit("2027-01-02T10:00:00Z", map[string]string{"a/late.go": lines("l", 99)})

	out := r.report("--since", "2026-12-01", "--until", "2027-01-01")
	// 10, 30 and 250 lines: average 96.7 rounds to 97, median 30, one over 200.
	wantRow(t, out, "| Commits | 3 | 97 | 30 | 1 |")
	wantRow(t, out, "target 200")
}

func TestReportSkipsMergeCommits(t *testing.T) {
	r := newRepo(t)
	r.git("2026-12-01T09:00:00Z", "checkout", "-q", "-b", "side")
	r.commit("2026-12-02T10:00:00Z", map[string]string{"a/a.go": lines("a", 40)})
	r.git("2026-12-02T11:00:00Z", "checkout", "-q", "main")
	r.commit("2026-12-02T12:00:00Z", map[string]string{"b/b.go": lines("b", 60)})
	r.git("2026-12-03T10:00:00Z", "merge", "-q", "--no-ff", "-m", "merge side", "side")

	out := r.report("--since", "2026-12-01", "--until", "2027-01-01")
	wantRow(t, out, "| Commits | 2 | 50 | 50 | 0 |")
}

func TestReportPullRequests(t *testing.T) {
	r := newRepo(t)
	base := r.git("2026-12-01T09:00:00Z", "rev-parse", "HEAD")
	r.commit("2026-12-02T10:00:00Z", map[string]string{"a/a.go": lines("a", 100)})
	mid := r.commit("2026-12-02T11:00:00Z", map[string]string{"a/b.go": lines("b", 150)})
	head := r.commit("2026-12-03T10:00:00Z", map[string]string{"c/c.go": lines("c", 50)})
	prs := filepath.Join(t.TempDir(), "prs.txt")
	content := "1 " + base + " " + mid + "\n" + "2 " + mid + " " + head + "\n"
	if err := os.WriteFile(prs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	out := r.report("--since", "2026-12-01", "--until", "2027-01-01", "--prs", prs)
	// Pull request 1 is 100+150 lines, pull request 2 is 50.
	wantRow(t, out, "| Pull requests | 2 | 150 | 150 | 1 |")
}

func TestReportNoCommits(t *testing.T) {
	r := newRepo(t)
	out := r.report("--since", "2026-12-01", "--until", "2027-01-01")
	wantRow(t, out, "| Commits | 0 | - | - | 0 |")
}
