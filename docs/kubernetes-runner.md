# Steps on Kubernetes

`dispatchyard-kubernetes-runner` is the runner plugin for Kubernetes. It runs
a leased step as a job on the node the lease holds, in one namespace, and
streams back the step's log and how it ended. It reaches the cluster only
as the broker's pod's service account, never with a kubeconfig file.

This page covers setting up the cluster and approving the plugin.
[Steps through the broker](runners.md) says how the broker starts it and
how an agent's step reaches it.

## Set up the cluster

Give steps a namespace of their own, with nothing else in it, and have it
enforce Pod Security's restricted level:

```sh
kubectl create namespace steps
kubectl label namespace steps pod-security.kubernetes.io/enforce=restricted
```

Being able to make jobs there is being able to make pods there. The
runner makes only the hardened pods described below, but whatever holds
the broker's pod's token could make others; the restricted level is what
keeps those from running privileged or reaching the node. Add a
NetworkPolicy for what steps may reach.

Run the broker in the cluster, and give its pod a service account that may
do this in the steps' namespace, and nothing more:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: dispatchyard-runner, namespace: steps}
rules:
  - {apiGroups: [batch], resources: [jobs], verbs: [create, delete]}
  - {apiGroups: [""], resources: [pods], verbs: [get, list, delete]}
  - {apiGroups: [""], resources: [pods/log], verbs: [get]}
```

Bind it to the broker's service account with a RoleBinding in the same
namespace. The runner also checks, when the broker starts it, that the
namespace enforces the restricted level, and refuses to run steps if it
does not. For that its service account may read that one namespace,
which takes a ClusterRole, since namespaces are cluster-wide, bound with
a ClusterRoleBinding:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: dispatchyard-runner-steps-namespace}
rules:
  - {apiGroups: [""], resources: [namespaces], resourceNames: [steps], verbs: [get]}
```

## Approve the plugin

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "kubernetes",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-kubernetes-runner",
  "grants": {
    "api": "https://kubernetes.default.svc",
    "namespace": "steps",
    "image": "registry.example.com/builder@sha256:...",
    "nodes": "builder-1 builder-2",
    "step_keys": "acme=BASE64 PUBLIC KEY",
    "cluster": "kubernetes.default.svc:443"
  },
  "reads": ["/var/run/secrets/kubernetes.io/serviceaccount"]
}
```

- `api` is the API server's https address as the broker's pod reaches it.
  The plugin starts with no environment, so it cannot find it alone.
- `namespace` is where steps run.
- `image` is the image every step runs in, as user and group 65532. Name
  it by its digest, so a pushed tag cannot change what runs.
- `nodes` are the nodes steps may run on, by name. A lease on any other
  machine is refused, so no step lands on a control-plane or system node.
  A node named `customer/name` is that customer's alone. Every customer's
  steps still run in the one `namespace`, with the same service account,
  so customers who must not meet in one namespace need brokers of their
  own.
- `step_keys` are the keys each customer's agents sign their steps with, one
  `customer=KEY` to a line, or `none` to run unsigned steps ([Signed
  steps](runners.md#signed-steps)).
- `min_caps`, which may be left out, is the least a step is held at, as
  `memory_bytes=N` and `cpu_millis=N`: 64 MiB and a tenth of a core unless
  you say otherwise. A cap below it is raised to it.
- `queues`, which may be left out, are the queues of Kueue that steps may wait in ([below](#let-kueue-decide-when-steps-start)).
- `cluster` is the API server's host and port. The plugin's sandbox lets it
  connect to that port only.

The plugin reads the pod's service account token and the cluster's
certificate from `/var/run/secrets/kubernetes.io/serviceaccount`, as any
program in a pod does. Its sandbox lets it read that directory only
because the approval lists it under `reads`.

## In the Helm chart

The chart runs the plugin in a container of its own, and mounts the service
account's token there alone, so a broker that someone took over has no way
into the cluster but to ask the runner. Make the namespace, the Role, the
ClusterRole and their bindings as above, for a service account in the
broker's namespace, and set:

```yaml
plugins:
  approvals:
    plugins:
      - name: kubernetes
        # publisher, program, grants and reads, as above
  runners:
    acme/builder-1: kubernetes
  kubernetesRunner:
    plugin: kubernetes
    serviceAccountName: dispatchyard-runner
  egress:
    to: [{ipBlock: {cidr: 192.0.2.10/32}}] # the API server's own address
    ports: [443, 6443]
```

Give `step_keys` your agents' keys here, not `none`: the broker cannot
change them.

## Let Kueue decide when steps start

If your cluster runs [Kueue](https://kueue.sigs.k8s.io), leased steps can wait in its queues with your other
jobs, in place of going to a node that the broker picked. Kueue then decides when a step starts and on which
nodes. The broker still gives the lease, keeps each agent and customer to their limits, asks people about
blockers and learns the step's size.

Make a LocalQueue in the steps' namespace, on a ClusterQueue that covers `cpu` and `memory`:

```yaml
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata: {name: team-a, namespace: steps}
spec: {clusterQueue: builders}
```

Don't call it `default`, and make no LocalQueue of that name in the steps' namespace: Kueue puts every job there
that names no queue in it, which would hold back the steps that go to nodes and the marks of signatures. The
runner refuses a grant of a queue called `default`.

Give it a name for leases in the runner's grants, beside `nodes`, which is `none` when every step goes to a queue:

```json
"queues": "builders=team-a"
```

Name the runner that serves it, as for a machine, and say in the lease policy which kinds of step go there
(`leasePolicy` in the chart, or the file that `lease_policy_file` names):

```json
{"queues": {"builders": {"kinds": ["build", "test"], "customers": ["acme"]}}}
```

- A step of those kinds gets its lease at once, unless its agent or customer holds as many as it may, or other
  steps are ahead of it. Leave `customers` out for everyone's steps. With several queues for a kind, a step goes
  to the one that holds the fewest.
- `customer/NAME=LOCALQUEUE` in the grants keeps a queue to one customer, as for nodes.
- The step's job is made suspended, with its lease's memory and processor time as its requests, so nothing but
  Kueue starts it. A step waits for up to a day, and stopping it or releasing its lease takes it out of the queue.
- Its pod has a scheduling gate, `dispatchyard.dev/run`, which the runner takes off once, as Kueue lets the job
  start. So a step begins only while a runner watches it. A job whose runner stopped before that never runs its
  step: it ends ten minutes after Kueue lets it start, and gives its room back. A step that began may run for a
  week.
- A step runs once. When Kueue takes its room back for another job, the run ends with an error and the step does
  not wait again: its agent asks for a new lease.
- The step's pod has its lease's memory as its limit, so a step from a queue that uses more is killed, where one
  on a machine is slowed. That holds each step to its lease on any node, also when several customers share the
  queue and its nodes: a node agent works for one customer and holds no other's steps.
- Where the step's node has a [node agent](kubernetes-nodes.md) of the lease's own customer, it holds and measures
  the step as well. With none, the broker does not learn how much memory the step used. Name machines and queues
  differently.
- For the gate, the runner may also patch jobs and pods in the steps' namespace. Add this to its Role:

  ```yaml
  - {apiGroups: [batch], resources: [jobs], verbs: [patch]}
  - {apiGroups: [""], resources: [pods], verbs: [patch]}
  ```

- Upgrade every broker before you turn this on: an older one can't read the leases it makes.

## What a step's job looks like

Beside each signed step's job, the runner makes a job named `dy-used-...` that
asks for no pod: it marks the step's signature as used, and the cluster deletes
it after 20 minutes ([Signed steps](runners.md#signed-steps)).

- It runs once (`backoffLimit: 0`, `restartPolicy: Never`), named
  `dy-` and the lease's id, on the lease's node, which its
  affinity names by the node's own name.
- The step's command is its arguments, with no shell between them.
- The lease's memory and processor time are the pod's requests, and its
  processor time is its limit too. It has no memory limit unless it is
  [from a queue](#let-kueue-decide-when-steps-start): a memory limit
  would kill the step when it reached it. The node agent of the step's
  node holds the pod at its memory instead ([Node agents on
  Kubernetes](kubernetes-nodes.md)); on a node with none, a step can use
  more memory than its lease and crowd out others there.
- It runs as user and group 65532, never root, and gets no service account
  token, no service links, no extra privileges, no capabilities and the
  runtime's default seccomp profile, which the restricted level allows.
- Its log is both of the step's streams together.
- Stopping a step deletes its pod with the grace asked for. The kubelet
  sends the step TERM, then KILL once the grace has passed.
- The job and its pod are deleted once the step has ended. A job that the
  cluster does not delete then, the runner goes on trying to delete, and the
  lease runs no other step meanwhile. A stopped step that may still run then
  ends its run with an error. Should the
  runner not be there to, the cluster deletes a finished job after ten
  minutes. A job whose runner stopped while its step ran keeps running
  until the step ends; the broker's log names any job or pod it could not
  delete.
- A pod that ends without its step, as an evicted one does, ends the run
  with an error.
- A step whose image cannot be pulled, or whose pod does not start within
  five minutes, ends with an error, and its job is deleted.
