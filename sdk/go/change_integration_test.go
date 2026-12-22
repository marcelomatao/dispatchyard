//go:build integration

package dispatchyard

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// changeCase is one case of the shared change fixtures
// (testdata/clients/changes.json).
type changeCase struct {
	Name           string            `json:"name"`
	NotARepository bool              `json:"not_a_repository"`
	Steps          []map[string]any  `json:"steps"`
	Change         map[string]uint64 `json:"change"`
}

func readChangeCases(t *testing.T) []changeCase {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash("../../testdata/clients/changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []changeCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil || len(f.Cases) == 0 {
		t.Fatalf("read the change fixtures: %v", err)
	}
	return f.Cases
}

// gitT runs git in dir as a test author, failing the test if git fails.
func gitT(ctx context.Context, t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeLines(t *testing.T, path string, n int) {
	t.Helper()
	var b strings.Builder
	for i := range n {
		b.WriteString("line " + string(rune('1'+i)) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seed returns a repository with one commit, a README.md of two lines, or
// an empty folder for a case that is not a repository.
func seed(t *testing.T, tc changeCase) string {
	t.Helper()
	dir := t.TempDir()
	if tc.NotARepository {
		return dir
	}
	gitT(t.Context(), t, dir, "init", "-q")
	writeLines(t, filepath.Join(dir, "README.md"), 2)
	gitT(t.Context(), t, dir, "add", "-A")
	gitT(t.Context(), t, dir, "commit", "-q", "-m", "start")
	return dir
}

// apply makes one step of a case in dir.
func apply(ctx context.Context, t *testing.T, dir string, step map[string]any) {
	t.Helper()
	switch {
	case step["write"] != nil:
		writeLines(t, filepath.Join(dir, step["write"].(string)), int(step["lines"].(float64)))
	case step["binary"] != nil:
		b := make([]byte, 256)
		for i := range b {
			b[i] = byte(i)
		}
		if err := os.WriteFile(filepath.Join(dir, step["binary"].(string)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	case step["delete"] != nil:
		if err := os.Remove(filepath.Join(dir, step["delete"].(string))); err != nil {
			t.Fatal(err)
		}
	case step["commit"] != nil:
		gitT(ctx, t, dir, "add", "-A")
		gitT(ctx, t, dir, "commit", "-q", "-m", step["commit"].(string))
	case step["rewrite"] != nil:
		gitT(ctx, t, dir, "checkout", "-q", "--orphan", "rewritten")
		gitT(ctx, t, dir, "add", "-A")
		gitT(ctx, t, dir, "commit", "-q", "-m", step["rewrite"].(string))
	default:
		t.Fatalf("unknown step %v", step)
	}
}

// Every case of the shared change fixtures: the step makes its commits
// under a lease, and the release carries what git says of them, with each
// count it cannot give left out.
func TestWithLeaseSendsTheChangeSize(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, tc := range readChangeCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			dir := seed(t, tc)
			f := newFakeBroker(t)
			var mu sync.Mutex
			var requests, releases []map[string]any
			leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "granted"}}.serve(f, "request_lease", &mu, &requests)
			leaseCall{Result: map[string]any{"lease_id": "lse_1", "state": "released"}}.serve(f, "release", &mu, &releases)
			c, _ := connectFake(t, f, time.Now())
			err := c.WithLease(t.Context(), RequestLeaseInput{SessionID: "ses_1", Kind: "build", Repo: "r", Command: "make", Dir: dir},
				func(ctx context.Context, _ Lease) error {
					for _, s := range tc.Steps {
						apply(ctx, t, dir, s)
					}
					return nil
				})
			if err != nil || len(releases) != 1 {
				t.Fatalf("WithLease: %v, releases %v", err, releases)
			}
			if _, sent := releases[0]["dir"]; sent {
				t.Error("the working copy's path was sent to the broker")
			}
			got, sent := releases[0]["change"]
			if tc.Change == nil {
				if sent {
					t.Errorf("release carried change %v, want none", got)
				}
				return
			}
			want := make(map[string]any, len(tc.Change))
			for k, v := range tc.Change {
				want[k] = float64(v)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("release carried change %v, want %v", got, want)
			}
		})
	}
}
