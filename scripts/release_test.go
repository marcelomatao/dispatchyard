package scripts

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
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

// provenanceEnv is what GitHub Actions sets for a tag push, as the release
// workflow passes it to release-provenance.sh.
func provenanceEnv() map[string]string {
	return map[string]string{
		"GITHUB_SERVER_URL":          "https://github.com",
		"GITHUB_REPOSITORY":          "marcelomatao/dispatchyard",
		"GITHUB_REPOSITORY_ID":       "123",
		"GITHUB_REPOSITORY_OWNER_ID": "456",
		"GITHUB_REF":                 "refs/tags/v1.2.3",
		"GITHUB_SHA":                 "3d3c42e5aac5ba805825da76410c181273ba90b1",
		"GITHUB_EVENT_NAME":          "push",
		"GITHUB_RUN_ID":              "789",
		"GITHUB_RUN_ATTEMPT":         "2",
		"RUNNER_ENVIRONMENT":         "github-hosted",
		"GO_VERSION":                 "1.27.5",
		"GORELEASER_VERSION":         "v2.20.6",
		"COSIGN_VERSION":             "v3.1.6",
		"SYFT_VERSION":               "v1.58.0",
	}
}

// runProvenance runs release-provenance.sh with only the given environment
// and PATH, and returns its output and error.
func runProvenance(t *testing.T, env map[string]string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed; release-provenance.sh needs it (GitHub's runners have it)")
	}
	cmd := exec.CommandContext(t.Context(), "bash", "release-provenance.sh")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w: %s", err, stderr.String())
	}
	return out, nil
}

func TestProvenancePredicate(t *testing.T) {
	out, err := runProvenance(t, provenanceEnv())
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		BuildDefinition struct {
			BuildType          string `json:"buildType"`
			ExternalParameters struct {
				Workflow struct {
					Ref        string `json:"ref"`
					Repository string `json:"repository"`
					Path       string `json:"path"`
				} `json:"workflow"`
			} `json:"externalParameters"`
			InternalParameters struct {
				GitHub map[string]string `json:"github"`
				Tools  map[string]string `json:"tools"`
			} `json:"internalParameters"`
			ResolvedDependencies []struct {
				URI    string            `json:"uri"`
				Digest map[string]string `json:"digest"`
			} `json:"resolvedDependencies"`
		} `json:"buildDefinition"`
		RunDetails struct {
			Builder  struct{ ID string } `json:"builder"`
			Metadata struct {
				InvocationID string `json:"invocationId"`
			} `json:"metadata"`
		} `json:"runDetails"`
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	bd := p.BuildDefinition
	checks := []struct{ name, got, want string }{
		{"buildType", bd.BuildType, "https://actions.github.io/buildtypes/workflow/v1"},
		{"workflow ref", bd.ExternalParameters.Workflow.Ref, "refs/tags/v1.2.3"},
		{"workflow repository", bd.ExternalParameters.Workflow.Repository, "https://github.com/marcelomatao/dispatchyard"},
		{"workflow path", bd.ExternalParameters.Workflow.Path, ".github/workflows/release.yml"},
		{"event", bd.InternalParameters.GitHub["event_name"], "push"},
		{"repository id", bd.InternalParameters.GitHub["repository_id"], "123"},
		{"owner id", bd.InternalParameters.GitHub["repository_owner_id"], "456"},
		{"runner", bd.InternalParameters.GitHub["runner_environment"], "github-hosted"},
		{"go", bd.InternalParameters.Tools["go"], "1.27.5"},
		{"goreleaser", bd.InternalParameters.Tools["goreleaser"], "v2.20.6"},
		{"cosign", bd.InternalParameters.Tools["cosign"], "v3.1.6"},
		{"syft", bd.InternalParameters.Tools["syft"], "v1.58.0"},
		{"builder", p.RunDetails.Builder.ID, "https://github.com/actions/runner/github-hosted"},
		{"invocation", p.RunDetails.Metadata.InvocationID, "https://github.com/marcelomatao/dispatchyard/actions/runs/789/attempts/2"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if len(bd.ResolvedDependencies) != 1 {
		t.Fatalf("resolvedDependencies = %+v, want the one source commit", bd.ResolvedDependencies)
	}
	src := bd.ResolvedDependencies[0]
	if want := "git+https://github.com/marcelomatao/dispatchyard@refs/tags/v1.2.3"; src.URI != want {
		t.Errorf("source uri = %q, want %q", src.URI, want)
	}
	if got := src.Digest["gitCommit"]; got != "3d3c42e5aac5ba805825da76410c181273ba90b1" {
		t.Errorf("source commit = %q", got)
	}
}

func TestProvenanceNeedsEveryVariable(t *testing.T) {
	for name := range provenanceEnv() {
		t.Run(name, func(t *testing.T) {
			env := provenanceEnv()
			delete(env, name)
			out, err := runProvenance(t, env)
			if err == nil {
				t.Fatalf("succeeded without %s:\n%s", name, out)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error does not name %s: %v", name, err)
			}
		})
	}
}

// TestSignPluginScript runs sign-plugin.sh as GoReleaser does: it signs a
// plugin with the key PLUGIN_SIGNING_KEY_FILE names, refuses without one,
// and does nothing when the build makes no archive.
func TestSignPluginScript(t *testing.T) {
	if testing.Short() {
		t.Skip("builds dispatchyard")
	}
	root := t.TempDir()
	key := root + "/release.key"
	keygen := exec.CommandContext(t.Context(), "go", "run", "./cmd/dispatchyard", "plugins", "keygen", "--out", key)
	keygen.Dir = ".."
	if out, err := keygen.CombinedOutput(); err != nil {
		t.Fatalf("keygen: %v\n%s", err, out)
	}
	program := root + "/dispatchyard-slack"
	if err := os.WriteFile(program, []byte("a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(env ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "scripts/sign-plugin.sh", program,
			"internal/plugins/slack/manifest.json", "linux", "amd64")
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	sig := "../dist/plugin-sigs/linux_amd64/dispatchyard-slack.sig"
	_ = os.Remove(sig)
	if out, err := run("PLUGIN_SIGNING_KEY_FILE=", "DISPATCHYARD_SKIP_PLUGIN_SIGNING="); err == nil ||
		!strings.Contains(out, "PLUGIN_SIGNING_KEY_FILE is not set") {
		t.Errorf("with no key: %v\n%s", err, out)
	}
	if out, err := run("PLUGIN_SIGNING_KEY_FILE=", "DISPATCHYARD_SKIP_PLUGIN_SIGNING=1"); err != nil {
		t.Errorf("skipped: %v\n%s", err, out)
	}
	if _, err := os.Stat(sig); err == nil {
		t.Fatal("a skipped run wrote a signature")
	}
	if out, err := run("PLUGIN_SIGNING_KEY_FILE="+key, "DISPATCHYARD_SKIP_PLUGIN_SIGNING=", "GOOS=windows", "GOARCH=arm64"); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = os.RemoveAll("../dist/plugin-sigs") })
	if _, err := os.Stat(sig); err != nil {
		t.Fatalf("no signature: %v", err)
	}
}

// TestEveryPluginIsReleased checks that the release builds, signs and
// archives every plugin program in cmd/ with the manifest of its package.
func TestEveryPluginIsReleased(t *testing.T) {
	b, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	config := string(b)
	plugins := map[string]string{
		"dispatchyard-slack": "slack", "dispatchyard-openbao": "openbao",
		"dispatchyard-model-accounts": "modelaccount",
		"dispatchyard-ssh-runner":     "sshrunner", "dispatchyard-kubernetes-runner": "kuberunner",
		"dispatchyard-a2a": "a2a", "dispatchyard-cedar": "cedar", "dispatchyard-rego": "rego",
	}
	dirs, err := os.ReadDir("../cmd")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if d.Name() != "dispatchyard" {
			if _, ok := plugins[d.Name()]; !ok {
				t.Errorf("cmd/%s is not a plugin this test knows; add it to the release and here", d.Name())
			}
		}
	}
	for binary, pkg := range plugins {
		manifest, build := "internal/plugins/"+pkg+"/manifest.json", "main: ./cmd/"+binary+"\n"
		if binary == "dispatchyard-rego" { // a module of its own
			manifest, build = "cmd/dispatchyard-rego/rego/manifest.json", "dir: ./cmd/dispatchyard-rego\n    main: .\n"
		}
		for _, want := range []string{
			build,
			"binary: " + binary + "\n",
			`scripts/sign-plugin.sh "{{ .Path }}" ` + manifest + ` "{{ .Os }}" "{{ .Arch }}"`,
			"src: " + manifest + "\n        dst: " + binary + ".manifest.json\n",
		} {
			if !strings.Contains(config, want) {
				t.Errorf("%s: .goreleaser.yaml lacks %q", binary, want)
			}
		}
	}
}
