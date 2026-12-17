package scripts

import (
	"os"
	"os/exec"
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
