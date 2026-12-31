# Node agents on Kubernetes

On Kubernetes, a node agent runs on every node, as a DaemonSet that the
`dispatchyard-node` chart installs. It does what a node agent does on any
machine ([Machines](machines.md)): it reports its node's room, so the
broker grants leases there, and records the most memory each step used.
It also holds each leased step's pod at the lease's memory, which the
Kubernetes runner's pods do not hold themselves.

## How a pod is held

1. The [Kubernetes runner](kubernetes-runner.md) runs a lease's step as a
   job on the lease's node, and tells the broker the uid of the step's pod
   once it runs. The broker records it on the lease, as the runner's word.
2. The node agent asks the broker every two seconds which of its node's
   leases are running in a pod, and with how much memory each was granted.
3. It asks the cluster which pods the runner made in the steps' namespace,
   by their label, and leaves alone any other pod the broker names.
4. For each one of its leases' pods, it finds the pod's own cgroup, which the kubelet named by
   the pod's uid, and writes the lease's memory there as `memory.high`.
   Above it the pod is slowed and its memory reclaimed. It is never killed
   for it. A step that came [from a queue](kubernetes-runner.md#let-kueue-decide-when-steps-start)
   has a memory limit of the same size on its pod too, and is killed at that.
5. Once the lease is no longer running, or the pod is gone, the agent
   sends the most memory the pod used, as it would a capped step's.

The agent finds pods and holds them. It makes, moves and stops nothing:
the cluster runs the pod. Of the Kubernetes API it may only list the pods of
the steps' namespace, and the broker holds no Kubernetes credentials for it.
While the API does not answer, the pods held stay held, and new ones are held
once it does.

## Install

First choose how the nodes join. With their own tokens, the cluster says
which node each is, and there is no code to make or to keep. With join
codes, an admin makes one for each node.

### Join with the nodes' tokens

It needs Kubernetes 1.30 or later. The kubelet puts a service account token
in each agent's pod, good for ten minutes and for the brokers alone. The
cluster signs it, and it names the pod and its node. The brokers check it
against the cluster's public keys, so they never reach the cluster and hold
no credentials for it.

1. Read the cluster's issuer and its public signing keys:

   ```sh
   kubectl get --raw /.well-known/openid-configuration | jq -r .issuer
   kubectl get --raw /openid/v1/jwks > east-keys.json
   ```

2. List the cluster in the brokers' `machine_clusters_file`, a JSON file, or
   in the `dispatchyard` chart's `machines.clusters`, which holds the keys
   themselves:

   ```json
   {"clusters": [{
     "name": "east",
     "issuer": "https://kubernetes.default.svc.cluster.local",
     "keys_file": "/etc/dispatchyard/east-keys.json",
     "audience": "dispatchyard",
     "service_account": "dispatchyard-nodes/nodes-dispatchyard-node",
     "customer": "acme"
   }]}
   ```

3. Install the chart, with the same audience:

   ```sh
   kubectl create namespace dispatchyard-nodes
   kubectl label namespace dispatchyard-nodes pod-security.kubernetes.io/enforce=privileged
   helm install nodes deploy/helm/dispatchyard-node -n dispatchyard-nodes \
     --set broker.address=https://dispatchyard.example.com:8444 \
     --set nodeTokens.audience=dispatchyard \
     --set stepsNamespace=steps \
     --set image.digest=sha256:...
   ```

   `stepsNamespace` is the namespace the [Kubernetes
   runner](kubernetes-runner.md) runs steps in, which must be there already.
   `service_account` is the chart's namespace and its DaemonSet's name.

Each node joins as the machine of its own name, in the cluster's customer.
A node whose certificate expired, as after a long outage, joins again by
itself when its agent's pod is made again: `kubectl delete` the pod if it
keeps restarting.

- **Listing a cluster trusts it:** whoever can make pods in the agents'
  namespace, or change nodes, decides which nodes join. Keep that namespace
  for the agents, and give the audience to nothing else.
- **A name is never taken over:** a node cannot join as a machine that
  joined with a code or from another cluster. Its join is refused, with 409.
- **When the cluster's signing keys change,** put the new key set in the
  keys file, which the brokers read at each join. A key taken out of it
  counts no more. A joined node keeps renewing its certificate, which needs
  no token.
- **Machine names** have at most 63 characters, so a node with a longer name
  cannot join.

### Join with codes

You need, for each node:

- **A join code:** an admin makes one on the board's Join a machine page
  for each node, named as the node is (`kubectl get nodes`), in the
  customer the leases on it are for.
- **The codes in a Secret,** one key for each node, holding that node's
  code:

  ```sh
  kubectl create namespace dispatchyard-nodes
  kubectl label namespace dispatchyard-nodes pod-security.kubernetes.io/enforce=privileged
  kubectl -n dispatchyard-nodes create secret generic node-join-codes \
    --from-literal=node-1=CODE-OF-NODE-1 --from-literal=node-2=CODE-OF-NODE-2
  ```

Then install the chart, with the broker's machines' address
(`machine_listen`, as the nodes reach it):

```sh
helm install nodes deploy/helm/dispatchyard-node -n dispatchyard-nodes \
  --set broker.address=https://dispatchyard.example.com:8444 \
  --set joinCodes.secretName=node-join-codes \
  --set stepsNamespace=steps \
  --set image.digest=sha256:...
```

Each agent joins with its own node's code the first time its pod starts,
and keeps the machine's identity in `identityDir` on the node, renewing it
by itself. Once a node has joined, its code is used up: take it out of the
Secret. Every node's agent pod can read the whole Secret as it joins, so
add a new node's code only just before that node joins, and keep no
unused code there. A node with no code waits, its pod restarting, until
one is added. A new node needs a new code.

A node is one customer's: its agent joins in the customer its code was
made in, or its cluster is listed for, and holds only that customer's leases' pods.

If a node is down longer than its certificate lasts, its agent cannot
renew it, and the join refuses to start with an expired identity: remove
the identity folder on the node and give it a new code.

If the brokers' certificate on the machines' port is not one the image
trusts, put its CA in a ConfigMap and set `broker.caConfigMap.name`.

## What the agent's pod may do

The agent writes to the node's own cgroups, as root, and keeps its
identity in a folder on the node. So its namespace must allow privileged
pods, and should hold nothing else. Its pod:

- runs as root, with no capabilities, no privilege escalation, a read-only
  root file system and the runtime's default seccomp profile;
- mounts the kubelet's pods' cgroup folder (`podsCgroup`) and its
  identity folder, whose file system is the disk it reports;
- gets no service links;
- gets a service account token that may list pods in `stepsNamespace` and
  nothing else, and, for the join, one that the cluster's API does not
  accept.

## The pods' cgroup folder

`podsCgroup` is where the kubelet puts pods' cgroups on the node:
`/sys/fs/cgroup/kubepods.slice` with the systemd cgroup driver, the
default, and `/sys/fs/cgroup/kubepods` with cgroupfs. Where the kubelet
runs under a cgroup root of its own, as on kind, it is
`/sys/fs/cgroup/kubelet.slice/kubelet-kubepods.slice`. Each needs cgroup
v2. The agent refuses to start on a folder that is not one with the
memory controller.

## What is not held

- A step on a node with no node agent is not held at its memory.
- The agent holds a pod within two seconds of the broker hearing of it.
  A step that fills its memory in less time is held only from then.
- The kubelet's MemoryQoS feature, off by default, sets `memory.high` on
  containers. The agent sets it on the pod, which holds them all, and
  sets it again whenever it finds it changed.
- A lease granted no memory holds its pod at none: the pod is measured
  only.
- A pod whose lease ended while its node's agent was restarting has no
  peak recorded.
- The agent reads each pod's memory every two seconds, and records the most it
  saw, without the file caches the kernel can take back. For a pod that was there
  before the agent started, or that ended within ten seconds, it records the
  kernel's own count, with the caches.
