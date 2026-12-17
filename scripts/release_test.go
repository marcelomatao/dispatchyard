package scripts

import (
	"bufio"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// TestGoreleaserConfigIsValid runs goreleaser check on the release config,
// which fails on an unknown or deprecated field. It needs goreleaser on the
// PATH and skips without it, unless DISPATCHYARD_REQUIRE_GORELEASER is set,
// as CI's release-config job sets it.
func TestGoreleaserConfigIsValid(t *testing.T) {
	bin, err := exec.LookPath("goreleaser")
	if err != nil {
		if os.Getenv("DISPATCHYARD_REQUIRE_GORELEASER") != "" {
			t.Fatal("goreleaser is not on the PATH, and DISPATCHYARD_REQUIRE_GORELEASER is set")
		}
		t.Skip("goreleaser is not installed; install it to check .goreleaser.yaml " +
			"(go install github.com/goreleaser/goreleaser/v2@<version>)")
	}
	cmd := exec.CommandContext(t.Context(), bin, "check", "--config", ".goreleaser.yaml")
	cmd.Dir = ".."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("goreleaser check: %v\n%s", err, out)
	}
}

// containerfile is the Dockerfile GoReleaser builds the release image from.
const containerfile = "../deploy/container/Dockerfile"

// fromPinned is a FROM line whose image carries a sha256 digest.
var fromPinned = regexp.MustCompile(`^FROM\s+\S+@sha256:[0-9a-f]{64}(\s|$)`)

// TestContainerImageIsPinnedAndNonRoot checks that every base image in the
// release Dockerfile is pinned by digest and that the image ends running as
// a numeric user that is not root.
func TestContainerImageIsPinnedAndNonRoot(t *testing.T) {
	f, err := os.Open(containerfile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	froms, user := 0, ""
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		fields := strings.Fields(strings.ToUpper(line))
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "FROM":
			froms++
			if !fromPinned.MatchString(line) {
				t.Errorf("line %d: %q: pin the base image by its sha256 digest", n, line)
			}
		case "USER":
			if f := strings.Fields(line); len(f) > 1 {
				user = f[1]
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if froms == 0 {
		t.Fatal("no FROM line found")
	}
	uid, _, _ := strings.Cut(user, ":")
	if uid == "" || uid == "0" || uid == "root" || strings.Trim(uid, "0123456789") != "" {
		t.Errorf("the image runs as user %q; want a numeric user that is not root", user)
	}
}
