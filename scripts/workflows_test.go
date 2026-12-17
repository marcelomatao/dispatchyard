package scripts

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// usesLine matches a workflow's uses: line, for a step or a reusable
	// workflow, and keeps the reference and the rest of the line.
	usesLine = regexp.MustCompile(`^\s*(?:-\s+)?uses:\s*["']?([^\s"'#]+)["']?(.*)$`)
	// pinnedAction is owner/repo[/path]@ and a full 40-character commit SHA.
	pinnedAction = regexp.MustCompile(`^[\w.-]+/[\w.-]+(?:/[\w./-]+)?@[0-9a-f]{40}$`)
	// pinnedImage is a docker:// action pinned by its sha256 digest.
	pinnedImage = regexp.MustCompile(`^docker://[^@\s]+@sha256:[0-9a-f]{64}$`)
	// versionComment is the "# v1.2.3" a pinned action carries, so a reader
	// and Dependabot can tell which release the SHA is.
	versionComment = regexp.MustCompile(`^\s*#\s*v\d`)
)

// unpinnedActions reads every workflow in dir and returns one line for each
// uses: that is not pinned to a full commit SHA with its version in a
// comment, and how many uses: lines it checked.
func unpinnedActions(dir string) ([]string, int, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		return nil, 0, err
	}
	var problems []string
	checked := 0
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			return nil, 0, err
		}
		sc := bufio.NewScanner(f)
		for n := 1; sc.Scan(); n++ {
			m := usesLine.FindStringSubmatch(sc.Text())
			if m == nil {
				continue
			}
			checked++
			ref, rest := m[1], m[2]
			where := fmt.Sprintf("%s:%d: uses: %s", filepath.Base(file), n, ref)
			switch {
			case strings.HasPrefix(ref, "./"):
				// An action from this repository is pinned by the checkout.
			case strings.HasPrefix(ref, "docker://"):
				if !pinnedImage.MatchString(ref) {
					problems = append(problems, where+" (pin the image by its sha256 digest)")
				}
			case !pinnedAction.MatchString(ref):
				problems = append(problems, where+" (pin it to a full 40-character commit SHA)")
			case !versionComment.MatchString(rest):
				problems = append(problems, where+" (add the version as a comment, like # v1.2.3)")
			}
		}
		err = sc.Err()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, 0, fmt.Errorf("read %s: %w", file, err)
		}
	}
	return problems, checked, nil
}

func TestWorkflowActionsArePinned(t *testing.T) {
	problems, checked, err := unpinnedActions("../.github/workflows")
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no uses: lines found in .github/workflows; is the path right?")
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestUnpinnedActionsAreFound(t *testing.T) {
	const sha = "3d3c42e5aac5ba805825da76410c181273ba90b1"
	tests := []struct {
		name   string
		line   string
		pinned bool
	}{
		{"sha with version", "      - uses: actions/checkout@" + sha + " # v7.0.1", true},
		{"job-level reusable workflow", "    uses: o/r/.github/workflows/x.yml@" + sha + " # v2.1.0", true},
		{"quoted", `      - uses: "actions/checkout@` + sha + `" # v7.0.1`, true},
		{"local action", "      - uses: ./.github/actions/setup", true},
		{"image by digest", "      - uses: docker://alpine@sha256:" + strings.Repeat("a", 64), true},
		{"tag", "      - uses: actions/checkout@v7", false},
		{"branch", "      - uses: actions/checkout@main", false},
		{"short sha", "      - uses: actions/checkout@3d3c42e # v7.0.1", false},
		{"sha without version", "      - uses: actions/checkout@" + sha, false},
		{"upper-case sha", "      - uses: actions/checkout@" + strings.ToUpper(sha) + " # v7.0.1", false},
		{"image by tag", "      - uses: docker://alpine:3", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			wf := "on: push\njobs:\n  a:\n    steps:\n" + tt.line + "\n"
			if err := os.WriteFile(filepath.Join(dir, "w.yml"), []byte(wf), 0o644); err != nil {
				t.Fatal(err)
			}
			problems, checked, err := unpinnedActions(dir)
			if err != nil {
				t.Fatal(err)
			}
			if checked != 1 {
				t.Fatalf("checked %d uses: lines, want 1", checked)
			}
			if got := len(problems) == 0; got != tt.pinned {
				t.Errorf("pinned = %v, want %v; problems: %v", got, tt.pinned, problems)
			}
		})
	}
}
