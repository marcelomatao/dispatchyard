package scripts

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// minCooldownDays is how long a new release waits before Dependabot proposes
// it. Most hijacked releases are found and pulled within days, so a release
// that has stood this long is much less likely to be one.
const minCooldownDays = 7

var cooldownDays = regexp.MustCompile(`(?m)^\s+default-days:\s*(\d+)\s*$`)

// cooldownProblems lists each update entry in a dependabot.yml that has no
// cooldown of at least minCooldownDays.
func cooldownProblems(cfg string) []string {
	_, updates, ok := strings.Cut(cfg, "\nupdates:\n")
	if !ok {
		return []string{"dependabot.yml has no updates list"}
	}
	entries := strings.Split("\n"+updates, "\n  - package-ecosystem:")[1:]
	if len(entries) == 0 {
		return []string{"dependabot.yml lists no ecosystems"}
	}
	var out []string
	for _, e := range entries {
		name := strings.TrimSpace(strings.SplitN(e, "\n", 2)[0])
		m := cooldownDays.FindStringSubmatch(e)
		if m == nil || !strings.Contains(e, "\n    cooldown:\n") {
			out = append(out, name+" has no cooldown")
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n < minCooldownDays {
			out = append(out, name+" waits "+m[1]+" days, fewer than "+strconv.Itoa(minCooldownDays))
		}
	}
	return out
}

func TestDependabotWaitsBeforeNewReleases(t *testing.T) {
	b, err := os.ReadFile("../.github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cooldownProblems(string(b)) {
		t.Error(p)
	}
}

func TestCooldownProblemsAreFound(t *testing.T) {
	for name, cfg := range map[string]string{
		"none":      "version: 2\nupdates:\n  - package-ecosystem: gomod\n    directory: /\n",
		"too short": "version: 2\nupdates:\n  - package-ecosystem: gomod\n    cooldown:\n      default-days: 2\n",
		"one missing": "version: 2\nupdates:\n  - package-ecosystem: gomod\n    cooldown:\n      default-days: 7\n" +
			"  - package-ecosystem: docker\n    directory: /\n",
	} {
		if len(cooldownProblems(cfg)) == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
}
