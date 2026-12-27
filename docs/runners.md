# Steps through the broker

A machine with a node agent runs its leases' steps itself: the agent's
`dispatchyard exec` caps its own process and becomes the step. A machine
that a runner plugin runs steps on has no node agent. There, the broker
runs the step through the runner, and `dispatchyard exec` only sends it
and streams it back.

The runners are [the ssh runner](ssh-runner.md) and the Kubernetes
runner. Each is its own program, which the broker starts through the
plugin host; neither is compiled into the broker.

## Name the machines

In cluster mode, the setting `runners` names each machine whose steps a
runner runs, by its customer, and the runner plugin that runs them, as
`customer/machine=plugin` pairs by commas. Only that customer's leases on
that machine go to the runner: another customer's `builder-1` is another
machine. Each plugin is one that `plugins_file` approves, of kind
`runner`, and the broker starts it once however many machines it runs:

```json
{
  "mode": "cluster",
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "runners": "acme/builder-1=ssh,acme/builder-2=ssh"
}
```

The machine names are the ones leases are granted on, which the plugin's
own `machines` or `nodes` grant also gives, there too with the customer
in front if the machine is one customer's alone. Local mode refuses the setting.

## Each machine still reports its room

The broker grants a lease only on a machine that has reported its room,
and only node agents report. So each machine a runner runs steps on runs
`dispatchyard node` too, joined to the broker under the same customer
and machine name as in `runners`, only to report its memory, processor
and disk. The node agent caps nothing there: the runner does. On a
machine reached over ssh, install and join the node agent as on any
other machine. On Kubernetes, the node agents run on every node as a
DaemonSet, and hold the runner's pods at their memory too: see [Node
agents on Kubernetes](kubernetes-nodes.md).

## Run a step

An agent runs its step as it would anywhere, naming its broker:

```sh
dispatchyard exec --lease lse_... --broker https://dispatchyard.example.com \
  --token-file /run/agent/token -- make check
```

The broker answers the lease's start by saying it holds a machine, with
the header `Dispatchyard-Lease-Holds: machine`, which it sends only when
it has runners, so exec sends the command to `POST /leases/v1/run`
instead. The broker
starts the lease by the runner, which runs the command on the machine
under the lease's caps. Exec writes what the step writes to its own
stdout and stderr, as it comes, and exits with the step's exit code, or
128 and the number of the signal that ended it. The program need not be
on the agent's machine. When the step ends, release the lease, as after
any step.

- A lease of another agent's is refused, and runs nothing.
- A lease on a machine with no runner stays granted, for its node agent:
  run its step on that machine, with no broker.
- When the lease is released while its step runs, the broker stops the
  step: TERM, then KILL ten seconds later. A lease taken back is not
  stopped: as on a node agent's machine, its owner is asked to hold or
  stop the step.
  Ten seconds is the least a runner gives a step, and it notes each step it
  is asked to stop in its own log.
- Interrupting exec stops the step the same way. The lease stays
  running; release it.
- When the answer ends before the step did, as when a connection drops,
  or the broker writes nothing for a minute, exec says so and exits 1.
  The step may still be running on its machine.
- A program that is not on the agent's machine is fine for a machine
  lease's step. For any other lease, the broker refuses the step without
  starting the lease, and exec says the program is missing.

The most memory the step used, as the runner reads it, is recorded on
the lease, as a node agent's reading would be, and is taken to count file
caches the kernel can take back.

## Signed steps

A runner runs what the broker sends it. So that a broker someone took over
cannot make up a step, change one or run one again, give each customer's
agents a key that the broker never has, and let the runner run only steps
signed with it.

1. Where the agent sends its steps from, make a key:

   ```sh
   dispatchyard keys step --out /run/agent/step.key
   ```

2. Add the line it prints to the runner plugin's `step_keys` grant, with the
   customer's id: `acme=BASE64 PUBLIC KEY`, one key to a line, as many as a
   customer needs.
3. Give the key to each step:

   ```sh
   dispatchyard exec --lease lse_... --broker https://dispatchyard.example.com \
     --token-file /run/agent/token --step-key /run/agent/step.key -- make check
   ```

`exec` signs the lease's id, the machine it holds, the command and the time.
It asks the broker which machine that is, and signs for one machine only. The
runner refuses a step that no key of the lease's customer signed, one signed
for another machine, one signed more than five minutes ago or ahead, one
signed before the runner started, and a signature that was used before.

With more than one broker, each has runners of its own. So a runner also marks
each signature as used where the machine's other runners look: the ssh runner
makes a folder in the login user's `/run/user/UID/dispatchyard-used`, and the
Kubernetes runner makes a job that asks for no pod, `dy-used-...`, in the
steps' namespace. Both go away on their own, in half an hour or less. All of a
machine's runners must log in as the same user, and all of a node's must use
the same namespace. The agent's and the runner's clocks must agree within five
minutes. A refused step does not run, and exec says why; its lease is running,
so release it.

`step_keys` is required. `none` runs steps with no signature, as the broker
sends them.

The signature is worth something only when the broker cannot change
`step_keys`: run the runner in [a container of its
own](plugins.md#a-plugin-in-a-container-of-its-own). A runner that the broker
starts takes its keys from the broker. Which of the customer's machines a step
is signed for is still the broker's word.

## The path

`POST /leases/v1/run` is on the broker's local socket and on HTTPS,
behind the same checks as the MCP endpoint, and is not an MCP tool, so
the model never sees a step's output through it. The body is
`{"lease_id": "...", "argv": ["program", ...]}`, at most 64 KiB, with
`machine`, `signed_at`, in nanoseconds since 1970, and `signature`, in
base64, when the agent signs its steps. When `machine` is not the one the
lease holds, the answer is 409 with that one in the header
`Dispatchyard-Lease-Machine`, and the lease is not started. The answer streams one JSON object a line: `started`, then `output` with
`stream` and base64 `data`, at most 64 KiB a line, then `exited` with
`code` and `signal`, or an `error` line when the step's end is not known.
An empty object, every 15 seconds, only keeps the answer open. Before it streams, the
answer is 404 for a lease that is not the caller's, 409 for one that is
not granted or whose machine has no runner, and 503 when the runner did
not run the step, which leaves the lease running.
