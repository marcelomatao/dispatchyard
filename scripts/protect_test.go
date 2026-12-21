package scripts

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type protection struct {
	RequiredStatusChecks struct {
		Strict   bool     `json:"strict"`
		Contexts []string `json:"contexts"`
	} `json:"required_status_checks"`
	EnforceAdmins              bool `json:"enforce_admins"`
	RequiredPullRequestReviews struct {
		RequireCodeOwnerReviews      bool `json:"require_code_owner_reviews"`
		RequiredApprovingReviewCount int  `json:"required_approving_review_count"`
		DismissStaleReviews          bool `json:"dismiss_stale_reviews"`
	} `json:"required_pull_request_reviews"`
	AllowForcePushes bool `json:"allow_force_pushes"`
	AllowDeletions   bool `json:"allow_deletions"`
}

func protectDryRun(t *testing.T) protection {
	t.Helper()
	script, err := filepath.Abs("protect-main.sh")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "bash", script, "--dry-run").Output()
	if err != nil {
		t.Fatalf("protect-main.sh --dry-run: %v", err)
	}
	var p protection
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("dry run did not print the settings as JSON: %v\n%s", err, out)
	}
	return p
}

// pullRequestJobs returns the names of the jobs in workflows that run on pull
// requests: the only checks a branch rule can wait for.
func pullRequestJobs(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	job := regexp.MustCompile(`(?m)^  ([a-z][a-z0-9-]*):\s*$`)
	jobs := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		on := s[strings.Index(s, "\non:"):strings.Index(s, "\njobs:")]
		if !strings.Contains(on, "pull_request:") {
			continue
		}
		for _, m := range job.FindAllStringSubmatch(s[strings.Index(s, "\njobs:"):], -1) {
			jobs[m[1]] = true
		}
	}
	return jobs
}

func TestProtectMainSettings(t *testing.T) {
	p := protectDryRun(t)
	if !p.RequiredStatusChecks.Strict {
		t.Error("checks must run on the branch as it will merge (strict)")
	}
	if p.RequiredPullRequestReviews.RequiredApprovingReviewCount < 1 || !p.RequiredPullRequestReviews.RequireCodeOwnerReviews {
		t.Error("a pull request needs an approving review from a code owner")
	}
	if !p.RequiredPullRequestReviews.DismissStaleReviews {
		t.Error("a new push must dismiss earlier approvals")
	}
	if p.AllowForcePushes || p.AllowDeletions {
		t.Error("main must refuse force pushes and deletion")
	}
	jobs := pullRequestJobs(t)
	want := []string{"commits", "secrets", "layers", "fresh-clone", "release-config", "image", "modules", "dco"}
	for _, c := range want {
		if !strings.Contains(strings.Join(p.RequiredStatusChecks.Contexts, " "), c) {
			t.Errorf("required checks %v leave out %q", p.RequiredStatusChecks.Contexts, c)
		}
	}
	for _, c := range p.RequiredStatusChecks.Contexts {
		if !jobs[c] {
			t.Errorf("required check %q is no job that runs on pull requests, so no pull request could ever merge", c)
		}
	}
}
