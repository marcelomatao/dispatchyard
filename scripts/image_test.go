package scripts

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// instruction is one Dockerfile instruction, with continuation lines joined.
type instruction struct {
	line int    // where it starts
	cmd  string // upper case, such as FROM
	args string // the rest, trimmed
}

// dockerInstructions reads a Dockerfile into its instructions, skipping
// blank lines and comments and joining lines that end in a backslash.
func dockerInstructions(r io.Reader) ([]instruction, error) {
	var out []instruction
	var cur strings.Builder
	start := 0
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") || (line == "" && cur.Len() == 0) {
			continue
		}
		if cur.Len() == 0 {
			start = n
		}
		more := strings.HasSuffix(line, `\`)
		cur.WriteString(strings.TrimSuffix(line, `\`))
		if more {
			cur.WriteString(" ")
			continue
		}
		cmd, args, _ := strings.Cut(strings.TrimSpace(cur.String()), " ")
		out = append(out, instruction{line: start, cmd: strings.ToUpper(cmd), args: strings.TrimSpace(args)})
		cur.Reset()
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if cur.Len() != 0 {
		return nil, fmt.Errorf("line %d: the last instruction ends in a backslash", start)
	}
	return out, nil
}

// execForm reports whether args is the exec form: a JSON array of strings
// with at least one element, so no shell starts the command.
func execForm(args string) bool {
	var argv []string
	return json.Unmarshal([]byte(args), &argv) == nil && len(argv) > 0 && argv[0] != ""
}

// numericNonRoot reports whether user is uid or uid:gid, both numeric, and
// the uid is not 0. A name could map to root in a later base image.
func numericNonRoot(user string) bool {
	uid, gid, hasGID := strings.Cut(user, ":")
	numeric := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	if !numeric(uid) || strings.Trim(uid, "0") == "" {
		return false
	}
	return !hasGID || numeric(gid)
}

// containerfileProblems returns one line for each way the Dockerfile in r
// breaks the release image's rules: every base pinned by digest, and a
// final stage that runs as a numeric non-root user, starts no shell for RUN
// and has an exec-form ENTRYPOINT.
func containerfileProblems(r io.Reader) ([]string, error) {
	ins, err := dockerInstructions(r)
	if err != nil {
		return nil, err
	}
	var problems []string
	final := -1
	for i, in := range ins {
		if in.cmd == "FROM" {
			final = i
			if !fromPinned.MatchString("FROM " + in.args) {
				problems = append(problems, fmt.Sprintf("line %d: FROM %s: pin the base image by its sha256 digest", in.line, in.args))
			}
		}
	}
	if final < 0 {
		return append(problems, "no FROM line"), nil
	}
	var user, entrypoint *instruction
	for i := final; i < len(ins); i++ {
		in := &ins[i]
		switch in.cmd {
		case "USER":
			user = in
		case "ENTRYPOINT":
			entrypoint = in
		case "RUN":
			if !strings.HasPrefix(in.args, "[") {
				problems = append(problems, fmt.Sprintf("line %d: RUN %s: the final stage has no shell; use the exec form", in.line, in.args))
			}
		}
	}
	switch {
	case user == nil:
		problems = append(problems, "the final stage sets no USER, so it runs as root")
	case !numericNonRoot(user.args):
		problems = append(problems, fmt.Sprintf("line %d: USER %s: want a numeric user that is not root, like 65532:65532", user.line, user.args))
	}
	switch {
	case entrypoint == nil:
		problems = append(problems, "the final stage has no ENTRYPOINT")
	case !execForm(entrypoint.args):
		problems = append(problems, fmt.Sprintf("line %d: ENTRYPOINT %s: use the exec form, a JSON array", entrypoint.line, entrypoint.args))
	}
	return problems, nil
}

func TestContainerfileFinalStage(t *testing.T) {
	f, err := os.Open(containerfile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	problems, err := containerfileProblems(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestContainerfileProblemsAreFound(t *testing.T) {
	const (
		pinned = "FROM gcr.io/distroless/static-debian13:nonroot@sha256:" +
			"8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5\n"
		good = pinned + "COPY a /a\nUSER 65532:65532\nENTRYPOINT [\"/a\"]\n"
	)
	tests := []struct {
		name string
		file string
		ok   bool
	}{
		{"good", good, true},
		{"uid only", pinned + "USER 65532\nENTRYPOINT [\"/a\"]\n", true},
		{"exec-form run", pinned + "RUN [\"/a\", \"init\"]\n" + "USER 1000\nENTRYPOINT [\"/a\"]\n", true},
		{"shell run in builder only", "FROM golang@sha256:" + strings.Repeat("a", 64) + " AS build\nRUN go build\n" + good, true},
		{"continued entrypoint", pinned + "USER 1000\nENTRYPOINT [\"/a\", \\\n  \"server\"]\n", true},
		{"base by tag", "FROM alpine:3\nUSER 1000\nENTRYPOINT [\"/a\"]\n", false},
		{"builder by tag", "FROM golang:1 AS build\n" + good, false},
		{"no user", pinned + "ENTRYPOINT [\"/a\"]\n", false},
		{"root by number", pinned + "USER 0:0\nENTRYPOINT [\"/a\"]\n", false},
		{"root as 00", pinned + "USER 00\nENTRYPOINT [\"/a\"]\n", false},
		{"named user", pinned + "USER nonroot\nENTRYPOINT [\"/a\"]\n", false},
		{"named group", pinned + "USER 1000:staff\nENTRYPOINT [\"/a\"]\n", false},
		{"user only in builder", "FROM golang@sha256:" + strings.Repeat("a", 64) + " AS build\nUSER 1000\n" +
			pinned + "ENTRYPOINT [\"/a\"]\n", false},
		{"shell run", pinned + "RUN chmod +x /a\nUSER 1000\nENTRYPOINT [\"/a\"]\n", false},
		{"shell entrypoint", pinned + "USER 1000\nENTRYPOINT /a server\n", false},
		{"empty entrypoint", pinned + "USER 1000\nENTRYPOINT []\n", false},
		{"no entrypoint", pinned + "USER 1000\n", false},
		{"no from", "USER 1000\nENTRYPOINT [\"/a\"]\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, err := containerfileProblems(strings.NewReader(tt.file))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(problems) == 0; got != tt.ok {
				t.Errorf("ok = %v, want %v; problems: %v", got, tt.ok, problems)
			}
		})
	}
}
