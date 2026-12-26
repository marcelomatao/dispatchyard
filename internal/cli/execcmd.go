package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/node"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

const execUsage = `usage: dispatchyard exec --lease ID [--socket PATH] -- COMMAND [ARGS...]
       dispatchyard exec --lease ID (--broker-socket PATH | --broker URL --token-file PATH)
                         [--key-env NAME=FIELD]... -- COMMAND [ARGS...]

Run a leased step. For a lease that holds a machine, it asks the node
agent on this machine, on its socket, to cap this process under lease ID,
which must be granted on this machine, then becomes COMMAND: the step and
all it starts are held at the cap, and the agent records the most memory
they used once they end. Without the cap, nothing runs.

For a model call's lease, which holds a model account, give the broker
instead, which starts the lease, and --vault: this command gets a key for
the account from the vault itself, signed in as the agent, and puts it in
COMMAND's environment, as DISPATCHYARD_KEY_ and each of the key's fields
in capitals, or as each NAME that --key-env gives. The broker is told only
the key's id, to revoke it once the lease is released: a broker that
someone took over cannot get it. Without the key, nothing runs.

Without --vault, a broker with a vault may offer a wrapped key instead,
which this command trades at the vault for the key. It takes one from a
local broker, and from a cluster's only with --key-from-broker, since a
broker that someone took over could trade it first or choose another.

A lease that request_lease gave a start token starts only with it: put
it in DISPATCHYARD_START_TOKEN, where this command reads it, shows it to
the node agent and takes it out of COMMAND's environment.

With a broker, a lease that holds a machine with no node agent of its
own, which the broker's settings name under runners, runs there
instead: the broker runs COMMAND on that machine through its runner,
under the cap, and this command writes what the step writes and exits
with its code, or 128 and the number of the signal that ended it.
COMMAND need not be on this machine. Interrupting this command stops
the step. A runner that trusts only its customers' keys runs COMMAND only
when --step-key signs it with one of them.

On the computer of a broker that dispatchyard up runs, no flag but
--lease is needed: that broker starts the lease. The step is held at the
lease's memory where the system can do so for a user, which is Linux with
systemd; elsewhere it runs unheld, and this command says so.

Flags:
`

// startTokenEnv is where exec reads a lease's start token.
const startTokenEnv = "DISPATCHYARD_START_TOKEN"

// defaultNodeSocket is where the node agent's socket is by default.
const defaultNodeSocket = "/run/dispatchyard/node.sock"

// runExec runs exec. It returns only when the step did not start here:
// it failed to, or it ran on its machine through the broker.
func runExec(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", execUsage)
		fs.PrintDefaults()
	}
	id := fs.String("lease", "", "the `id` of the step's lease, granted on this machine")
	socket := fs.String("socket", defaultNodeSocket, "the node agent's socket `path`")
	var b brokerOptions
	fs.StringVar(&b.socket, "broker-socket", "", "a local broker's MCP socket `path`, to start a model call")
	fs.StringVar(&b.broker, "broker", "", "a cluster's broker, as an https `URL`, to start a model call")
	fs.StringVar(&b.tokenFile, "token-file", "", "the `file` with the agent's access token for --broker")
	fs.StringVar(&b.caFile, "ca-file", "", "the PEM `file` of the CA that issued --broker's certificate, if not the system's")
	fs.StringVar(&b.stepKey, "step-key", "", "the private key `file` to sign a step with that a runner runs, as dispatchyard keys step makes it")
	b.vault.flags(fs)
	fs.BoolVar(&b.brokerKey, "key-from-broker", false, "take a model call's key that --broker passes on, instead of getting it with --vault")
	var names stringList
	fs.Var(&names, "key-env", "put the key's `field` in variable NAME, as NAME=FIELD; may be repeated")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if _, err := os.Stat(*socket); !b.set() && *socket == defaultNodeSocket && errors.Is(err, os.ErrNotExist) {
		// No node agent is on this computer: the broker of dispatchyard up
		// starts the steps here.
		if path, ok := upSocket(home.mcpSocket); ok {
			b.socket = path
		}
	}
	switch {
	case *id == "":
		printf(stderr, "dispatchyard exec: name the step's lease with --lease\n\n")
	case fs.NArg() == 0:
		printf(stderr, "dispatchyard exec: give the command after --\n\n")
	default:
		// A machine lease's program need not be here when a runner runs
		// its step there, which only the broker's answer tells.
		path, lookErr := exec.LookPath(fs.Arg(0))
		if lookErr != nil && !b.set() {
			printf(stderr, "dispatchyard exec: %v\n", lookErr)
			return 127
		}
		if lookErr != nil {
			// Only a machine lease's step can run with no program here;
			// sending it first starts nothing else, since the broker
			// refuses any other lease without starting it.
			if len(names) == 0 && !b.vault.set() {
				code, err := runOnBroker(ctx, b, *id, fs.Args(), stdout, stderr)
				if _, refused := errors.AsType[notRun](err); !refused {
					if err != nil {
						printf(stderr, "dispatchyard exec: %v\n", err)
						return 1
					}
					return code
				}
			}
			printf(stderr, "dispatchyard exec: %v\n", lookErr)
			return 127
		}
		env, err := prepare(ctx, *socket, b, names, *id)
		argv := fs.Args()
		if errors.Is(err, errHoldsHere) && len(names) == 0 && !b.vault.set() {
			// The broker's own computer has no node agent: the step runs
			// here, held at its memory where this system can.
			var memory uint64
			if memory, err = startHere(ctx, b, *id, os.Getenv(startTokenEnv)); err == nil {
				path, argv = hold(ctx, *id, memory, path, argv, stderr)
				env = stepEnviron()
			}
		}
		if errors.Is(err, errHoldsMachine) {
			// Its machine has no node agent of its own here: the broker
			// runs the step there, through that machine's runner.
			if len(names) > 0 || b.vault.set() {
				printf(stderr, "dispatchyard exec: lease %s holds a machine, not a model account, so its step gets no key: leave out --key-env and --vault\n", *id)
				return 2
			}
			code, err := runOnBroker(ctx, b, *id, fs.Args(), stdout, stderr)
			if err != nil {
				printf(stderr, "dispatchyard exec: %v\n", err)
				return 1
			}
			return code
		}
		if err != nil {
			printf(stderr, "dispatchyard exec: %v\n", err)
			return 1
		}

		// The process is in the step's cgroup, or has its key, now; the
		// step replaces it.
		err = syscall.Exec(path, argv, env) //nolint:gosec // the command its caller asked to run
		printf(stderr, "dispatchyard exec: %v\n", err)
		return 126
	}
	fs.Usage()
	return 2
}

// prepare readies this process for the step of lease id and returns its
// environment: capped by the node agent on socket, or, with a broker, its
// model call started with the key put in the environment.
func prepare(ctx context.Context, socket string, b brokerOptions, names []string, id string) ([]string, error) {
	if !b.set() {
		if len(names) > 0 || b.vault.set() {
			return nil, errors.New("--key-env and --vault are for a model call: give --broker-socket or --broker")
		}
		_, err := askCap(ctx, socket, id, os.Getenv(startTokenEnv))
		return stepEnviron(), err
	}
	if b.socket != "" && b.broker != "" {
		return nil, errors.New("give --broker-socket or --broker, not both")
	}
	if b.vault.set() {
		return prepareOwnKey(ctx, b, names, id)
	}
	started, err := startModelCall(ctx, b, id, nil)
	if err != nil {
		return nil, err
	}
	if started.Wrapped == "" {
		if len(names) > 0 {
			return nil, fmt.Errorf("lease %s started with no key, since the broker has no vault, so --key-env has none to give", id)
		}
		return withModel(stepEnviron(), started.Model), nil
	}
	if b.broker != "" && !b.brokerKey {
		return nil, fmt.Errorf("lease %s is running with no key: the broker offered one, which this command takes only with --key-from-broker; "+
			"release it, and get the key with --vault", id)
	}
	fields, err := unwrapKey(ctx, started.VaultAddress, started.Wrapped)
	if err != nil {
		return nil, fmt.Errorf("lease %s is running with no key: %w; release it", id, err)
	}
	env, err := keyEnv(withModel(stepEnviron(), started.Model), fields, names)
	if err != nil {
		return nil, fmt.Errorf("lease %s is running with no key: %w; release it", id, err)
	}
	return env, nil
}

// modelEnv is where a model call's step finds the model that the broker
// chose for it.
const modelEnv = "DISPATCHYARD_MODEL"

// withModel is env with the model that the broker chose, if it chose one
// that can be a model's name, and with no other in its place.
func withModel(env []string, model string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, modelEnv+"=") })
	if lease.ValidModel(model) {
		env = append(env, modelEnv+"="+model)
	}
	return env
}

// prepareOwnKey is prepare for a model call whose step gets its key from
// the vault itself, before the lease starts. If the lease does not start,
// the key is given up.
func prepareOwnKey(ctx context.Context, b brokerOptions, names []string, id string) ([]string, error) {
	_, _, brokerToken, err := b.client()
	if err != nil {
		return nil, err
	}
	key, err := b.vault.get(ctx, brokerToken)
	if err != nil {
		return nil, err
	}
	env, err := keyEnv(stepEnviron(), key.fields, names)
	if err == nil {
		var started mcptransport.LeaseStarted
		if started, err = startModelCall(ctx, b, id, key); err == nil {
			env = withModel(env, started.Model)
		}
	}
	if err != nil {
		if gerr := key.giveUp(ctx); gerr != nil {
			err = fmt.Errorf("%w; the key %s could not be given up, so it lives until it expires: %w", err, key.lease.ID, gerr)
		}
		return nil, err
	}
	return env, nil
}

// stepEnviron is this process's environment without the lease's start
// token, which is for exec alone.
func stepEnviron() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, startTokenEnv+"=")
	})
}

// stringList is a flag that may be given more than once.
type stringList []string

func (l *stringList) String() string     { return fmt.Sprint(*l) }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// askCap asks the node agent on socket to cap this process under lease
// id, showing its start token, and returns the cap.
func askCap(ctx context.Context, socket, id, token string) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, fmt.Errorf("reach the node agent: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := json.NewEncoder(conn).Encode(node.CapRequest{Lease: id, StartToken: token}); err != nil {
		return 0, fmt.Errorf("ask the node agent: %w", err)
	}
	var a node.CapAnswer
	if err := json.NewDecoder(io.LimitReader(conn, 64<<10)).Decode(&a); err != nil {
		return 0, fmt.Errorf("read the node agent's answer: %w", err)
	}
	if a.Error != "" {
		return 0, fmt.Errorf("the node agent did not cap the step: %s", a.Error)
	}
	return a.MemoryBytes, nil
}
