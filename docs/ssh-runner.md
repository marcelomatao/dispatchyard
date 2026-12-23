# Steps on machines over ssh

`dispatchyard-ssh-runner` is the runner plugin for machines that the broker
reaches over ssh. It runs a leased step on the lease's machine in a systemd
scope that holds it at the lease's caps, and streams back what the step
writes and how it ended. It runs a step only on a machine whose host key
you granted.

How an agent's step is sent to a runner is not built yet. This page covers
setting up the machines and approving the plugin.

## Set up each machine

The runner logs in as one user on each machine and makes each step's scope
in that user's own systemd manager. It needs no root and no bus daemon.

- **A Linux machine with cgroup v2 and systemd.** The login user's manager
  must be allowed to cap memory and processor time. systemd allows this by
  default (`Delegate=pids memory cpu` in `user@.service`).
- **Lingering for the login user,** so its manager runs while nobody is
  logged in: `sudo loginctl enable-linger dy`.
- **The runner's public key** in that user's `~/.ssh/authorized_keys`.
- **`/bin/sh`.** The runner starts each step through it, whatever the login
  shell is.

Each step runs in `dy-LEASE.scope`, held at `MemoryHigh` (the lease's
memory) and `CPUQuotaPerSecUSec` (its processor time). A step that tries to
use more memory is slowed and its memory reclaimed. It is never killed for
it. The step's process is in its scope before any of the step runs. If the
scope cannot be made, the step does not run.

## Approve the plugin

Make a key for the runner, with no passphrase, and keep the private half in
a file only the broker's user can read:

```sh
ssh-keygen -t ed25519 -N '' -C dispatchyard-runner -f /etc/dispatchyard/runner-key
```

Collect the machines' host keys, and check each one against the machine
itself before you trust it:

```sh
ssh-keyscan -t ed25519 10.0.0.5 10.0.0.6 > runner-known-hosts
```

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "ssh",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-ssh-runner",
  "grants": {
    "machines": "builder-1=dy@10.0.0.5\nbuilder-2=dy@10.0.0.6:2222",
    "known_hosts": "10.0.0.5 ssh-ed25519 AAAA...\n[10.0.0.6]:2222 ssh-ed25519 AAAA...",
    "key": "/etc/dispatchyard/runner-key",
    "ssh": "the builders' ssh ports, 10.0.0.5:22 and 10.0.0.6:2222"
  }
}
```

- `machines` gives each machine, one to a line, as `name=user@host`, with
  `:port` when it is not 22. The name is the machine's name to the broker.
- `known_hosts` holds the machines' host keys as lines of an OpenSSH
  `known_hosts` file. A machine whose host key is not here is never logged
  in to.
- `key` is the path of the runner's private key.
- `ssh` records which addresses the runner reaches. The broker does not
  enforce it yet.

## What the runner does not do

- It passes no variables to a step. Runners run machine leases, never a
  model call's, so no model key goes through one.
- It gives a step no input.
- A step's output goes back to the broker only. Nothing is written on the
  machine besides what the step writes itself.
