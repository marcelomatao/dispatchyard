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
- Interrupting exec stops the step the same way. The lease stays
  running; release it.
- When the answer ends before the step did, as when a connection drops,
  or the broker writes nothing for a minute, exec says so and exits 1.
  The step may still be running on its machine.
- A program that is not on the agent's machine is fine for a machine
  lease's step. For any other lease, the broker refuses the step without
  starting the lease, and exec says the program is missing.

The most memory the step used, as the runner reads it, is recorded on
the lease, as a node agent's reading would be.

## The path

`POST /leases/v1/run` is on the broker's local socket and on HTTPS,
behind the same checks as the MCP endpoint, and is not an MCP tool, so
the model never sees a step's output through it. The body is
`{"lease_id": "...", "argv": ["program", ...]}`, at most 64 KiB. The
answer streams one JSON object a line: `started`, then `output` with
`stream` and base64 `data`, at most 64 KiB a line, then `exited` with
`code` and `signal`, or an `error` line when the step's end is not known.
An empty object, every 15 seconds, only keeps the answer open. Before it streams, the
answer is 404 for a lease that is not the caller's, 409 for one that is
not granted or whose machine has no runner, and 503 when the runner did
not run the step, which leaves the lease running.
