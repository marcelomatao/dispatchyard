package scripts

import (
	"os"
	"strings"
	"testing"
)

// modulesJobProblems lists what the modules job in ci.yml lacks: it must
// check the module cache against go.sum, find go.mod and go.sum tidy, and
// build without letting the go command change either file.
func modulesJobProblems(workflow string) []string {
	job := jobBlock(workflow, "modules")
	if job == "" {
		return []string{"ci.yml has no modules job"}
	}
	var out []string
	for _, want := range []string{"go mod download", "go mod verify", "go mod tidy -diff", "-mod=readonly"} {
		if !strings.Contains(job, want) {
			out = append(out, "the modules job does not run "+want)
		}
	}
	if _, rego, ok := strings.Cut(job, "working-directory: cmd/dispatchyard-rego\n"); !ok {
		out = append(out, "the modules job leaves out the Rego plugin's module")
	} else {
		for _, want := range []string{"go mod verify", "go mod tidy -diff", "go build -mod=readonly"} {
			if !strings.Contains(rego, want) {
				out = append(out, "the modules job does not run "+want+" for the Rego plugin's module")
			}
		}
	}
	if !strings.Contains(job, "GOFLAGS: -mod=readonly") {
		out = append(out, "the modules job does not set GOFLAGS: -mod=readonly")
	}
	return out
}

func TestModulesJobChecksTheModules(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range modulesJobProblems(string(b)) {
		t.Error(p)
	}
}

func TestModulesJobProblemsAreFound(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	for _, drop := range []string{"go mod verify", "go mod tidy -diff", "GOFLAGS: -mod=readonly", "working-directory: cmd/dispatchyard-rego"} {
		broken := strings.ReplaceAll(wf, drop, "true")
		if len(modulesJobProblems(broken)) == 0 {
			t.Errorf("dropping %q from the modules job was not caught", drop)
		}
	}
	if len(modulesJobProblems("jobs:\n  other:\n    runs-on: x\n")) == 0 {
		t.Error("a workflow with no modules job was not caught")
	}
}
