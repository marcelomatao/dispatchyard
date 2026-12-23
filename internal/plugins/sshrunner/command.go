package sshrunner

import (
	"slices"
	"strings"
)

// gate is what the step's shell runs first: it says its process id,
// which the step keeps, after pidMark, since a login shell's start-up
// files may print first, and waits for a line on its input, which the
// runner sends once the process is in its scope, so nothing of the step
// runs uncapped. The step itself gets no input. Its program does not
// start with "-", which runner.Check refuses, so no shell's exec reads it
// as an option (dash's exec takes no "--").
const gate = `echo "` + pidMark + `$$"; IFS= read -r go || exit 111; exec "$@" </dev/null`

// pidMark comes before the process id on the gate's line.
const pidMark = "dispatchyard-pid "

// posixShells are the login shells whose quoting the runner's command
// line is written for.
var posixShells = []string{"sh", "bash", "dash", "zsh", "ksh", "mksh", "ash", "yash", "busybox"}

// posixShell reports whether path is one of posixShells.
func posixShell(path string) bool {
	return path != "" && slices.Contains(posixShells, path[strings.LastIndexByte(path, '/')+1:])
}

// gateFailed is the exit code of a step whose gate never opened.
const gateFailed = 111

// remoteCommand is the command line ssh hands the login shell: a POSIX
// shell running the gate, then argv, each word quoted, so no word of the
// step is read by a shell.
func remoteCommand(argv []string) string {
	words := []string{"exec", "/bin/sh", "-c", quote(gate), "sh"}
	for _, a := range argv {
		words = append(words, quote(a))
	}
	return strings.Join(words, " ")
}

// quote makes s one word to a POSIX shell, whatever it holds.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
