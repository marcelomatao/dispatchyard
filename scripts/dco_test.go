package scripts

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// dcoCommit makes an empty commit with the given author and message.
func (r *repo) dcoCommit(author, email, message string) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "git", "commit", "-q", "--allow-empty", "-m", message)
	cmd.Dir = r.dir
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME="+author, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+author, "GIT_COMMITTER_EMAIL="+email,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git commit: %v\n%s", err, out)
	}
}

func runDCO(t *testing.T, dir, rng string) (string, error) {
	t.Helper()
	script, err := filepath.Abs("check-dco.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", script, rng)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDCO(t *testing.T) {
	tests := []struct {
		name    string
		author  string
		email   string
		message string
		ok      bool
		says    string
	}{
		{"signed by the author", "Ana Lima", "ana@example.com",
			"add a thing\n\nSigned-off-by: Ana Lima <ana@example.com>", true, ""},
		{"not signed", "Ana Lima", "ana@example.com",
			"add a thing", false, "no Signed-off-by"},
		{"signed by someone else", "Ana Lima", "ana@example.com",
			"add a thing\n\nSigned-off-by: Bo Chen <bo@example.com>", false, "ana@example.com"},
		{"sign-off only quoted in the body", "Ana Lima", "ana@example.com",
			"add a thing\n\nSigned-off-by: Ana Lima <ana@example.com>\n\nmore text after", false, "no Signed-off-by"},
		{"email case differs", "Ana Lima", "Ana@Example.com",
			"add a thing\n\nSigned-off-by: Ana Lima <ana@example.com>", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRepo(t)
			base := r.git("2026-11-01T10:00:00Z", "rev-parse", "HEAD")
			r.dcoCommit(tt.author, tt.email, tt.message)
			out, err := runDCO(t, r.dir, base+"..HEAD")
			if (err == nil) != tt.ok {
				t.Fatalf("check-dco.sh ok=%v, want %v\n%s", err == nil, tt.ok, out)
			}
			if !strings.Contains(out, tt.says) {
				t.Fatalf("output does not mention %q:\n%s", tt.says, out)
			}
		})
	}
}

// Merge commits are made by GitHub or the maintainer, not by a contributor,
// so only the commits they bring in are checked.
func TestDCOSkipsMergeCommits(t *testing.T) {
	r := newRepo(t)
	base := r.git("2026-11-01T10:00:00Z", "rev-parse", "HEAD")
	r.git("2026-11-01T10:00:00Z", "checkout", "-q", "-b", "side")
	r.dcoCommit("Ana Lima", "ana@example.com", "side\n\nSigned-off-by: Ana Lima <ana@example.com>")
	r.git("2026-11-01T10:00:00Z", "checkout", "-q", "main")
	r.dcoCommit("Ana Lima", "ana@example.com", "main\n\nSigned-off-by: Ana Lima <ana@example.com>")
	r.git("2026-11-01T10:00:00Z", "merge", "-q", "--no-ff", "-m", "merge side", "side")
	if out, err := runDCO(t, r.dir, base+"..HEAD"); err != nil {
		t.Fatalf("check-dco.sh failed on a merge of signed commits: %v\n%s", err, out)
	}
}

func TestDCORefusesNoRange(t *testing.T) {
	if out, err := runDCO(t, t.TempDir(), ""); err == nil {
		t.Fatalf("check-dco.sh passed with no range:\n%s", out)
	}
}
