# Joining machines

In cluster mode, each machine that runs steps has a node agent. A machine
joins a customer with a one-time code and then holds a short-lived
certificate of its own, which names it and which it renews by itself. No
password is copied to the machine.

## Set up the brokers once

Make the certificate authority that issues the machines' certificates:

```sh
dispatchyard keys machine-ca --trust-domain dy.example.com --out /etc/dispatchyard
```

It writes `machine-ca.crt` and `machine-ca.key`, the key readable by its
owner only, and refuses to replace either: a new CA ends every machine's
certificate. Give both files to every broker of the cluster and add to
their settings:

```json
{
  "machine_listen": ":8444",
  "machine_ca_cert_file": "/etc/dispatchyard/machine-ca.crt",
  "machine_ca_key_file": "/etc/dispatchyard/machine-ca.key"
}
```

The brokers serve machines on `machine_listen`, over TLS 1.3 with the
cluster's certificate. Without these settings no machine can join.

`machine_clusters_file` is optional. It lists the Kubernetes clusters whose
nodes [join with their own tokens](kubernetes-nodes.md#join-with-the-nodes-tokens),
with no join code.

## Join a machine

1. An admin opens **Join a machine** on the board, at
   `/board/machines/join?customer=CUSTOMER`, names the machine and makes a
   code. The code works once, for ten minutes, and the page shows it only
   once. The log keeps only its SHA-256.
2. On the machine, run the command the page shows, with the brokers'
   machines' address:

   ```sh
   dispatchyard node join --broker https://dy.example.com:8444 --code CODE
   ```

   Add `--broker-ca FILE` when the cluster's TLS certificate is not issued
   by a CA the machine already trusts.

The machine makes its own key, and the key never leaves it. Its identity
is kept in `/var/lib/dispatchyard/node` (`--dir`), for its owner only. Its
SPIFFE ID is `spiffe://TRUST-DOMAIN/customer/CUSTOMER/machine/MACHINE`.

## Run the node agent

Once the machine has joined, run the node agent on it, as a service that
restarts when it stops:

```sh
dispatchyard node --broker https://dy.example.com:8444
```

Every fifteen seconds (`--every`) it measures the machine's memory, its
disk (the file system at `--disk`, `/` by default), its processor and,
when `nvidia-smi` is on the PATH, its NVIDIA cards, and reports them with
the machine's certificate. The brokers record each report as the room of
the machine the certificate names, never a name the report gives, and
the board's Machines page shows it as it arrives. It measures on Linux
only for now.

A report also holds the memory each leased step the node agent holds uses
at that moment, [capped here](#cap-leased-steps) or in a
[Kubernetes pod](kubernetes-nodes.md), without file caches the kernel can
take back. The brokers keep the rest of the step's room reserved until its
lease is released, so a step that starts small can still grow to its
size. A step that no report measures keeps its whole size reserved, and so
does every step's disk, which is not measured.

That has a cost. What such a step already uses is missing from what the machine
reports as free, and its whole size is kept beside that. So a step that uses all of
its disk, or all of its memory with no node agent to measure it, takes up to twice
its size until its lease is released, and fewer steps fit on the machine at once. If
steps wait for disk that looks free, lower the disk floors in the lease policy to
what your steps need, or give the machine more disk.

Update the brokers before the node agents. An older broker refuses a
report with steps, and the node agent then sends it the machine's room
alone; but an older broker beside a newer one on the same database cannot
read a report the newer one recorded.

The node agent runs nothing and stops nothing on anyone's behalf.

## Cap leased steps

To hold each leased step at its memory cap, give the node agent a cgroup
v2 folder of its own and run it as root, so it can move steps into it:

```sh
dispatchyard node --broker https://dy.example.com:8444 --cgroup-root /sys/fs/cgroup/dispatchyard
```

It then listens on `/run/dispatchyard/node.sock` (`--socket`), for every
local user unless `--socket-group` names the group, by name or id, whose
members alone may use it, such as the group the agents' steps run as. An
agent runs a step under a lease granted on this machine with:

```sh
DISPATCHYARD_START_TOKEN=START_TOKEN dispatchyard exec --lease LEASE_ID -- make test
```

`START_TOKEN` is the lease's start token, which `request_lease` gives the
agent when it asks for output version 3. The broker starts such a lease
only for a step that shows its token, so another local user who learns the
lease's id, which the board and the log show, cannot start it. `exec` takes
the token out of the step's environment. A lease asked for with an older
output version has no token, and starts without one.

`dispatchyard exec` asks the node agent to cap its own process under the
lease, then becomes the command. The node agent caps the process that
asks, which the kernel names, never one a request names. It puts it in a
cgroup of its own with `memory.high` set to the room the broker held for
the lease, so a step that tries to use more is held at the cap and
slowed, never killed. The node agent never holds a step below a floor of
its own, 64 MiB unless `--min-cap` gives another number of bytes: a lower
cap from the broker is raised to it, and the agent logs that it did. If the
node agent refuses or cannot be reached, `dispatchyard exec` runs nothing.

When the step and all it started have ended, the node agent records with the
lease the most memory it saw them use, reading it five times a second, without
the file caches the kernel can take back. For a step it capped before it was
restarted, or one that ended within a second, it records the kernel's own count
instead (`memory.peak`, Linux 5.19 or later). That count holds the caches too, and
the record says which of the two it is.

When the brokers are out of reach, the caps hold: they are the kernel's
to keep, and the node agent never lifts one. A step's peak is kept in
the node's folder (`pending/`) until the brokers take it, through
outages and restarts of the node agent, which on starting again watches
the steps it capped before. No new step starts while the brokers are out
of reach, since its lease cannot be checked.

## Renewal

A certificate lasts an hour. The running node agent renews it with the
certificate itself, over mutual TLS, two thirds into its life, with a new
key each time. Only the machine's latest certificate renews. If the
brokers cannot be reached until the certificate expires, the node agent
exits with an error and the machine joins again with a new code, or a
Kubernetes node [with its token](kubernetes-nodes.md#join-with-the-nodes-tokens).
