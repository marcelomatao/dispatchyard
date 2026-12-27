# Steps on machines over ssh

`dispatchyard-ssh-runner` is the runner plugin for machines that the broker
reaches over ssh. It runs a leased step on the lease's machine in a systemd
scope that holds it at the lease's caps, and streams back what the step
writes and how it ended. It runs a step only on a machine whose host key
you granted.

This page covers setting up the machines and approving the plugin.
[Steps through the broker](runners.md) says how the broker starts it and
how an agent's step reaches it.

## Set up each machine

The runner logs in as one user on each machine and makes each step's scope
in that user's own systemd manager. It needs no root and no bus daemon.

- **A Linux machine with cgroup v2 and systemd.** The login user's manager
  must be allowed to cap memory and processor time. systemd allows this by
  default (`Delegate=pids memory cpu` in `user@.service`).
- **Lingering for the login user,** so its manager runs while nobody is
  logged in: `sudo loginctl enable-linger dy`.
- **The runner's public key** in that user's `~/.ssh/authorized_keys`.
- **A POSIX login shell** for that user, such as bash, dash or zsh, and
  `/bin/sh`. The runner quotes each word of a step as a POSIX shell reads
  it, and refuses a machine whose login shell is another kind, such as fish.
- **Unix socket forwarding** allowed for that user in sshd, as it is by
  default: no `AllowStreamLocalForwarding no` in `sshd_config`, and no
  `restrict` or `no-port-forwarding` on the runner's key in
  `authorized_keys`. The runner reaches the user's systemd manager this
  way.

Each step runs in `dy-LEASE.scope`, held at `MemoryHigh` (the lease's
memory) and `CPUQuotaPerSecUSec` (its processor time). A step that tries to
use more memory is slowed and its memory reclaimed. It is never killed for
it. The step's process is in its scope before any of the step runs. If the
scope cannot be made, the step does not run.

The most memory the step used is recorded as systemd counts it (`MemoryPeak`, or
`MemoryCurrent` read five times a second where it has no peak). That count holds the
file caches the kernel can take back, and systemd has none without them, so such a
run raises no [learned size](learning.md) above the floor.

## Approve the plugin

Make a key for the runner, with no passphrase, and keep the private half in
a file only the broker's user can read:

```sh
ssh-keygen -t ed25519 -N '' -C dispatchyard-runner -f /etc/dispatchyard/runner-key
```

Collect the machines' host keys, and check each one against the machine
itself before you trust it. The runner asks each machine for the kinds of
host key granted for it, so granting the ed25519 key alone is enough:

```sh
ssh-keyscan -t ed25519 192.0.2.5 192.0.2.6 > runner-known-hosts
```

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "ssh",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-ssh-runner",
  "grants": {
    "machines": "builder-1=dy@192.0.2.5\nbuilder-2=dy@192.0.2.6:2222",
    "known_hosts": "192.0.2.5 ssh-ed25519 AAAA...\n[192.0.2.6]:2222 ssh-ed25519 AAAA...",
    "key": "/etc/dispatchyard/runner-key",
    "step_keys": "acme=BASE64 PUBLIC KEY",
    "ssh": "192.0.2.5:22, 192.0.2.6:2222"
  }
}
```

- `machines` gives each machine, one to a line, as `name=user@host`, with
  `:port` when it is not 22. The name is the machine's name to the broker.
- A machine in `machines` may be named `customer/name`, such as
  `acme/builder-1=dy@192.0.2.5`: only that customer's leases run steps
  there. A machine with no customer in its name is every customer's.
- `known_hosts` holds the machines' host keys as lines of an OpenSSH
  `known_hosts` file, each naming its machine as `machines` does, plainly
  or hashed. Lines with patterns or markers grant nothing. A machine with
  no key here is refused, and one whose host key is not here is never
  logged in to.
- `key` is the path of the runner's private key.
- `step_keys` are the keys each customer's agents sign their steps with, one
  `customer=KEY` to a line, or `none` to run unsigned steps ([Signed
  steps](runners.md#signed-steps)).
- `min_caps`, which may be left out, is the least a step is held at, as
  `memory_bytes=N` and `cpu_millis=N`: 64 MiB and a tenth of a core unless
  you say otherwise. A cap below it is raised to it.
- `ssh` is the address of every machine in `machines`, as `host:port`,
  separated by commas. The plugin's sandbox lets it connect to those ports
  only.

## What the caps are, and are not

The caps keep honest steps from crowding each other out. They are not a
wall between steps: every step on a machine runs as the same login user,
who owns the systemd manager the scopes are in. A step could raise its own
cap, leave its scope, or signal another lease's step. Run steps of
different trust as different login users, on different machines.

If the ssh connection drops while a step runs, the runner cannot tell how
the step ended, and says so; the step may still be running on the machine.

## What the runner does not do

- It passes no variables to a step. Runners run machine leases, never a
  model call's, so no model key goes through one.
- It gives a step no input.
- A step's output goes back to the broker only. Nothing is written on the
  machine besides what the step writes itself and, for a [signed
  step](runners.md#signed-steps), the mark that its signature was used. Those
  marks belong to the login user, so a step could remove one.
