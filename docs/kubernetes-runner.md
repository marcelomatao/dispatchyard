# Steps on Kubernetes

`dispatchyard-kubernetes-runner` is the runner plugin for Kubernetes. It runs
a leased step as a job on the node the lease holds, in one namespace, and
streams back the step's log and how it ended. It reaches the cluster only
as the broker's pod's service account, never with a kubeconfig file.

How an agent's step is sent to a runner is not built yet. This page covers
setting up the cluster and approving the plugin.

## Set up the cluster

Run the broker in the cluster, and give its pod a service account that may
do this in the namespace steps run in, and nothing more:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: dispatchyard-runner, namespace: steps}
rules:
  - {apiGroups: [batch], resources: [jobs], verbs: [create, get, delete]}
  - {apiGroups: [""], resources: [pods], verbs: [get, list, delete, deletecollection]}
  - {apiGroups: [""], resources: [pods/log], verbs: [get]}
```

Bind it to the broker's service account with a RoleBinding in the same
namespace.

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
    "cluster": "the cluster's API server, kubernetes.default.svc:443"
  }
}
```

- `api` is the API server's https address as the broker's pod reaches it.
  The plugin starts with no environment, so it cannot find it alone.
- `namespace` is where steps run.
- `image` is the image every step runs in. Name it by its digest, so a
  pushed tag cannot change what runs.
- `cluster` records which address the runner reaches. The broker does not
  enforce it yet.

The plugin reads the pod's service account token and the cluster's
certificate from `/var/run/secrets/kubernetes.io/serviceaccount`, as any
program in a pod does.

## What a step's job looks like

- It runs once (`backoffLimit: 0`, `restartPolicy: Never`), named
  `dy-` and the lease's id, on the lease's node by its
  `kubernetes.io/hostname` label.
- The step's command is its arguments, with no shell between them.
- The lease's memory and processor time are the pod's requests, and its
  processor time is its limit too. It has no memory limit: a memory limit
  would kill the step when it reached it. Holding it at its memory is the
  node agent's job.
- It gets no service account token, no service links, no extra privileges
  and the runtime's default seccomp profile.
- Its log is both of the step's streams together.
- Stopping a step deletes its pod with the grace asked for. The kubelet
  sends the step TERM, then KILL once the grace has passed.
- The job and its pod are deleted once the step has ended.
- A step whose image cannot be pulled, or whose pod does not start within
  five minutes, ends with an error, and its job is deleted.
