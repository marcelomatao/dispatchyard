// Package cli parses the dispatchyard command line and hands each command to
// the package that does its work. It holds no domain logic.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
)

const usage = `usage: dispatchyard <command> [flags]

Commands:
  up         set up and run a broker for yourself, on this computer
  server     run a broker server
  mcp        serve the broker's MCP tools to an agent on stdin and stdout
  migrate    set up the cluster's Postgres schema, as the role that owns it
  node       run the node agent on this machine
  exec       run a leased step under its lease's memory cap
  ctl        talk to a running broker
  login      sign in to a cluster's broker through its sign-in provider
  blockers   list, show and answer agents' blockers
  agents     list a customer's agents
  customers  create and list customers
  rules      list, propose and confirm the rules that answer blockers
  learned    list what the broker learned from its log, and roll it back
  log        verify that event logs are unbroken hash chains, replay one, and move one
  plugins    make a publisher's key, and sign and check a plugin
  keys       make the keys a cluster's brokers sign with and issue machines' certificates with
  version    print the version

Run "dispatchyard <command> --help" for a command's flags.
`

// command is one of the binary's top-level commands.
type command struct {
	name    string
	summary string
	// flags adds the command's own flags to fs and returns the function that
	// runs it once they are parsed. Nil means the command is not built yet.
	flags func(fs *flag.FlagSet) runFunc
}

// runFunc runs a command and returns the process exit code.
type runFunc func(ctx context.Context, version string, stdout, stderr io.Writer) int

var commands = []command{
	{name: "up", summary: "set up and run a broker for yourself, on this computer", flags: upFlags},
	{name: "server", summary: "run a broker server", flags: serverFlags},
	{name: "mcp", summary: "serve the broker's MCP tools to an agent on stdin and stdout", flags: mcpFlags},
	{name: "migrate", summary: "set up the cluster's Postgres schema, as the role that owns it", flags: migrateFlags},
	{name: "node", summary: "run the node agent on this machine", flags: nodeFlags},
	{name: "ctl", summary: "talk to a running broker"},
	{name: "login", summary: "sign in to a cluster's broker through its sign-in provider", flags: loginFlags},
}

// callGroups are the commands that call a broker's admin API, by group.
var callGroups = map[string][]call{
	"agents":    agentCalls,
	"blockers":  blockerCalls,
	"customers": customerCalls,
	"rules":     ruleCalls,
	"learned":   learnedCalls,
}

// Run runs the command line args (without the program name) until it is done
// or ctx is, and returns the process exit code: 0 for success, 1 for a
// failure, 2 for a usage error.
func Run(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printf(stderr, "%s", usage)
		return 2
	}
	switch args[0] {
	case "--version", "-version", "version":
		printf(stdout, "dispatchyard %s\n", version)
		return 0
	case "help", "--help", "-help", "-h":
		printf(stdout, "%s", usage)
		return 0
	}
	if args[0] == "ctl" {
		return runCtl(ctx, args[1:], version, stdout, stderr)
	}
	if args[0] == "log" {
		if len(args) >= 2 && args[1] == "verify" {
			return runLogVerify(ctx, "log verify", args[2:], stdout, stderr)
		}
		if len(args) >= 2 {
			switch args[1] {
			case "replay":
				return runLogReplay(ctx, args[2:], stdout, stderr)
			case "remove":
				return runLogRemove(ctx, args[2:], os.Stdin, stdout, stderr)
			case "export":
				return runLogExport(ctx, args[2:], stdout, stderr)
			case "import":
				return runLogImport(ctx, args[2:], stdout, stderr)
			}
		}
		printf(stderr, logVerifyUsage+"\nRun \"dispatchyard log verify --help\" for its flags,\nor \"dispatchyard log replay --help\" for the replay of a log.\n\"dispatchyard log export\" and \"dispatchyard log import\" move a customer to another broker,\nand \"dispatchyard log remove\" makes what one says unreadable.\n", "log verify")
		return 2
	}
	if args[0] == "plugins" {
		return runPlugins(ctx, args[1:], stdout, stderr)
	}
	if slices.Equal(args, []string{"judgment", "agent"}) {
		return runJudgmentAgent(os.Stdin, stdout, stderr)
	}
	if args[0] == "exec" {
		return runExec(ctx, args[1:], stdout, stderr)
	}
	if args[0] == "node" && len(args) >= 2 && args[1] == "join" {
		return runNodeJoin(ctx, args[2:], stdout, stderr)
	}
	if args[0] == "keys" {
		if len(args) >= 2 && args[1] == "checkpoint" {
			return runKeysCheckpoint(args[2:], stdout, stderr)
		}
		if len(args) >= 2 && args[1] == "install" {
			return runKeysInstall(args[2:], stdout, stderr)
		}
		if len(args) >= 2 && args[1] == "step" {
			return runKeysStep(args[2:], stdout, stderr)
		}
		if len(args) >= 2 && args[1] == "machine-ca" {
			return runKeysMachineCA(args[2:], stdout, stderr)
		}
		printf(stderr, keysUsage+"\nRun \"dispatchyard keys checkpoint --help\" for its flags, or see "+
			"\"dispatchyard keys install --help\", \"dispatchyard keys machine-ca --help\" and "+
			"\"dispatchyard keys step --help\".\n")
		return 2
	}
	if calls, ok := callGroups[args[0]]; ok {
		return runGroup(ctx, args[0], calls, args[1:], stdout, stderr)
	}
	for _, c := range commands {
		if c.name == args[0] {
			return runCommand(ctx, c, args[1:], version, stdout, stderr)
		}
	}
	printf(stderr, "dispatchyard: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func runCommand(ctx context.Context, c command, args []string, version string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard "+c.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "usage: dispatchyard %s [flags]\n\n%s.\n\nFlags:\n", c.name, c.summary)
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "print the version and exit")
	var run runFunc
	if c.flags != nil {
		run = c.flags(fs)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		printf(stdout, "dispatchyard %s %s\n", c.name, version)
		return 0
	}
	if run != nil {
		return run(ctx, version, stdout, stderr)
	}
	printf(stderr, "dispatchyard %s: not built yet\n", c.name)
	return 1
}

const ctlUsage = `usage: dispatchyard ctl [flags] <command> [flags]

Commands:
  log verify   check that event logs are unbroken hash chains

Run "dispatchyard ctl <command> --help" for a command's flags.

Flags:
`

// runCtl runs the ctl command: its own flags, then a subcommand.
func runCtl(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard ctl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", ctlUsage)
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		printf(stdout, "dispatchyard ctl %s\n", version)
		return 0
	}
	if rest := fs.Args(); len(rest) >= 2 && rest[0] == "log" && rest[1] == "verify" {
		return runLogVerify(ctx, "ctl log verify", rest[2:], stdout, stderr)
	}
	fs.Usage()
	return 2
}

// printf writes to a terminal stream. There is nothing useful to do when that
// write fails, so the error is dropped here, in one place.
func printf(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}
