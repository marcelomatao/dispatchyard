# Helm chart

The chart in [`dispatchyard/`](dispatchyard) runs Dispatchyard's broker in cluster mode: one broker or more
on Postgres, serving only over TLS, with sign-in for people and access tokens for agents. It can also serve node
agents on a port of their own, copy checkpoints to a locked bucket, and start approved plugins.

It is not published to any chart repository yet: install it from this folder.

## What the chart refuses

The chart does not render, so `helm install` stops before anything is made, without:

- a TLS Secret (`tls.secretName`) and `publicURL`, a lower-case https address with no path;
- sign-in for people: `oidc.issuer` (https), `oidc.clientID` and `oidc.clientSecret.secretName`;
- the agents' tokens: `agents.authServers` and at least one agent in `agents.registered`, the agents file;
- at least one role mapping in `roles.groups`;
- Postgres: `postgres.host`, the app and owner password Secrets, and `postgres.sslmode` set to
  `verify-full`, unless `postgres.allowInsecureSSLModeForTests` is true;
- the keys Secret (`keys.secretName`) and the checkpoint key's id (`keys.checkpointKeyID`);
- the network policy's Postgres and issuer peers (`networkPolicy.postgres.to`, `networkPolicy.issuers.to`);
- with `machines.enabled`, the machines' CA Secret, and a machines' port other than the HTTPS one;
- with `checkpointCopy.enabled`, the bucket, region, access key and its Secret, a lock of 1 to 36500 days,
  the store's peers, and an endpoint that is https;
- with plugins approved, the programs volume; a vault or notifier that is not an approved plugin; and a vault
  address that is not https;
- more than one replica on a claim that is not `ReadWriteMany`, unless it is an `existingClaim` or
  `persistence.allowReadWriteOnceForTests` is true.

`values.schema.json` also refuses an unknown value, a wrong type, and Postgres names other than plain
lower-case names.

## Before installing

### Kubernetes

The chart needs no feature gate and no particular Kubernetes version for its keys. The broker refuses a key
file that its group or others may read, and a Secret volume's files belong to root and are readable by
everyone in the pod. So an init container, `copy-keys`, running as the broker's user 65532, copies each key
from the keys Secret into an in-memory `emptyDir` with mode 0400 (`dispatchyard keys install`), and the broker
reads those copies. The copies live only as long as the pod. A key changed in the Secret takes effect when
the pod restarts.

The install test proves this on Kubernetes 1.37, on a kind cluster with no feature gates: the copied keys
are mode 0400 and owned by 65532, and the broker reads them. Other Kubernetes versions have not been tested.
The chart relies only on init containers and in-memory `emptyDir` volumes, which are long-stable features.

The data volume's root must be writable by user 65532. Avoid `fsGroup` where you can: a recursive ownership
change can make the customers' key files in `keys_dir` group-readable, which the broker refuses.

### The namespace

Label it for the restricted Pod Security Standard. The chart's pods meet it, and the API server then refuses
any pod that does not:

```bash
kubectl create namespace dispatchyard
kubectl label namespace dispatchyard \
  pod-security.kubernetes.io/enforce=restricted pod-security.kubernetes.io/enforce-version=latest
```

### Postgres

Make two roles, the database and the schema, as a superuser, before the first install. The owner role owns
the tables and runs `dispatchyard migrate`; the app role is the one the broker connects as, which may only read
and append to the log, and keep people's sign-in sessions:

```sql
CREATE ROLE dispatchyard_owner LOGIN PASSWORD '...';
CREATE ROLE dispatchyard_app LOGIN PASSWORD '...';
CREATE DATABASE dispatchyard OWNER dispatchyard_owner;
\connect dispatchyard
CREATE SCHEMA dispatchyard AUTHORIZATION dispatchyard_owner;
```

The server must offer TLS with a certificate for `postgres.host`: the chart connects with
`sslmode=verify-full`. Put the CA certificate that signed it in a Secret named by `postgres.caSecret.name`, or
leave that empty if the image's CA certificates cover it.

### Keys

The broker never makes the keys that every broker of the cluster shares or that others must already trust.
Make them once and keep a copy somewhere safe: losing the master key makes every sealed field unreadable.

```bash
head -c 32 /dev/urandom > master.key         # wraps the customers' keys
head -c 32 /dev/urandom > answer.key         # signs answers; clients trust it by its id
dispatchyard keys checkpoint --out cp1.key   # signs checkpoints; keep cp1.pub for log verify
kubectl -n dispatchyard create secret generic dispatchyard-keys \
  --from-file=master.key --from-file=answer.key --from-file=cp1.key
```

Then set `keys.secretName: dispatchyard-keys` and `keys.checkpointKeyID: cp1`.

### The other Secrets

The client secret and the passwords reach the pods as environment variables, exactly as stored, so store
them with no line break at the end (`--from-literal`, or a file written with `printf %s`):

```bash
kubectl -n dispatchyard create secret tls dispatchyard-tls --cert broker.crt --key broker.key
kubectl -n dispatchyard create secret generic dispatchyard-oidc --from-literal=client-secret='...'
kubectl -n dispatchyard create secret generic dispatchyard-postgres-app --from-literal=password='...'
kubectl -n dispatchyard create secret generic dispatchyard-postgres-owner --from-literal=password='...'
```

Register `https://<publicURL's host>/auth/callback` as the redirect URL at the sign-in provider. If the
provider or the agents' token issuers use a private CA, put its certificates in a ConfigMap named by
`trustedCA.configMapName`; the broker then trusts those in place of the image's own.

### Optional parts

**Two or more brokers.** `server.replicas` sets how many run. One leads, through a lease in Postgres: it sweeps
the leases (queues, lapses, take-backs) and takes the checkpoints. Every broker serves agents, people and
machines, and when the leader goes, another takes over within about 20 seconds: the leader's lease lasts 15
seconds and the others try every 5. A former leader's writes fail on its old term, so no lease is granted
twice.

Every broker reads and writes `keys_dir` and `checkpoint_dir`, so they must all mount the data volume: set
`persistence.accessModes: [ReadWriteMany]`, on storage that offers it, or give such a claim in
`persistence.existingClaim`. A customer's key is made once, by whichever broker links it in first, and the
others read it.

With more than one broker, the Deployment rolls one at a time, a PodDisruptionBudget lets one go at a time,
the brokers are spread over nodes where the cluster has them, and the Service sends each client to the same
broker (`sessionAffinity: ClientIP`): an agent's MCP session lives in the broker that opened it. When that
broker goes, the agent's client connects again and goes on with its same session, which lives in the log.

**Lease policy.** `leasePolicy` is the lease policy file as an object: the floors of each kind of step, the
bands of a machine's use and the limits per agent and customer. A key left out keeps the broker's default.

**Machines.** With `machines.enabled`, the broker serves node agents on `machines.port` (8444), and the
Service has that port too. Make the machines' CA once and keep it with the other keys: a new CA ends every
machine's certificate.

```bash
dispatchyard keys machine-ca --trust-domain dy.example.com --out .
kubectl -n dispatchyard create secret generic dispatchyard-machine-ca \
  --from-file=machine-ca.crt --from-file=machine-ca.key
```

Then set `machines.caSecret.name: dispatchyard-machine-ca` and list the node agents in
`machines.ingressFrom`. Node agents join at `https://<publicURL's host>:8444` (see `docs/machines.md`), so the
broker's TLS certificate must name that host for them too.

**Metrics.** With `metrics.enabled`, each broker's pod serves Prometheus metrics at `/metrics` on
`metrics.port` (9090), over plain HTTP. List your monitoring in `metrics.ingressFrom`, and scrape the pods: the
Service has no such port, since each broker has numbers of its own.

**A locked copy of the checkpoints.** With `checkpointCopy.enabled`, each signed checkpoint is also written to
a bucket made with object lock, locked for `checkpointCopy.lockDays`. The secret access key comes from a Secret
and joins the keys `copy-keys` makes owner-only. List the store in `checkpointCopy.egress.to`.

**Plugins.** `plugins.approvals` is the plugins file (`docs/plugins.md`). The programs are not in the broker's
image: give a volume that holds them, with each one's manifest and signature beside it, in `plugins.programs`,
such as an image volume, and name each program by its path under `/opt/dispatchyard/plugins`. The broker copies
each program it checked into a volume of its own and runs it from there. A secret grant names a file
`/etc/dispatchyard/keys/plugin-FILE`, filled from `plugins.secrets`. `plugins.vault` and `plugins.notifier` name
the vault and notifier among the approved plugins, and `plugins.egress` lists what they may reach.

## Install

Every value is documented in [`values.yaml`](dispatchyard/values.yaml). A minimal set:

```yaml
image:
  digest: sha256:...   # there is no release yet: pin the image you built or pulled
publicURL: https://dispatchyard.example.com
tls: {secretName: dispatchyard-tls}
oidc:
  issuer: https://id.example.com
  clientID: dispatchyard
  clientSecret: {secretName: dispatchyard-oidc}
roles:
  groups:
    - {group: dy-admins, roles: [admin]}
agents:
  authServers: [https://id.example.com]
  registered:
    - {name: build-bot, issuer: https://id.example.com, client_id: build-bot, owner: ops, customer: acme}
postgres:
  host: postgres.example.com
  caSecret: {name: dispatchyard-postgres-ca}
  app: {passwordSecret: {name: dispatchyard-postgres-app}}
  owner: {passwordSecret: {name: dispatchyard-postgres-owner}}
keys: {secretName: dispatchyard-keys, checkpointKeyID: cp1}
networkPolicy:
  ingressFrom:
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ingress}}
  postgres:
    to: [{ipBlock: {cidr: 192.0.2.10/32}}]
  issuers:
    to: [{ipBlock: {cidr: 198.51.100.0/24}}]
```

```bash
helm install dispatchyard deploy/helm/dispatchyard -n dispatchyard -f my-values.yaml --wait
```

What it makes:

- a Job, run by Helm before the install, that runs `dispatchyard migrate` as the owner role, with a
  NetworkPolicy of its own; both are deleted once it succeeds;
- the broker's Deployment: one replica with the `Recreate` strategy, or `server.replicas` rolled one at a
  time, with a PodDisruptionBudget;
- a Service with the HTTPS listener: the board, the admin API (gRPC and JSON under `/v1/`), `/events/v1`,
  the MCP endpoint and the answer key set at `/.well-known/dispatchyard-answer-keys`; and the machines' port
  when machines are served;
- a PersistentVolumeClaim for `keys_dir` and `checkpoint_dir`, kept when the release is uninstalled;
- a ConfigMap with the settings file, the roles file and the agents file, and, when they are set, the lease
  policy, the checkpoint copy's file and the plugins file, none of which holds a secret;
- NetworkPolicies: every pod of the release is denied all traffic but what is listed. The broker takes only
  its HTTPS port, from `networkPolicy.ingressFrom` (empty: no one), and the machines' port from
  `machines.ingressFrom`, and reaches only DNS, Postgres, the issuers, and the object store and plugins' peers
  when they are listed.

The Postgres URL in the settings names no password: each pod gets its role's password as `PGPASSWORD`. The
owner's password reaches only the migrate Job. The probes call `/v1/health` over HTTPS, which answers without
sign-in.

## Upgrade

```bash
helm upgrade dispatchyard deploy/helm/dispatchyard -n dispatchyard -f my-values.yaml --wait
```

Helm runs the migrate Job again first, so the schema is at the new release's version before the new broker
starts; on an up-to-date schema it changes nothing. If it fails, the upgrade stops, the old broker keeps
running, and the Job stays for its log (`kubectl -n dispatchyard logs job/dispatchyard-migrate`). With
`migrate.enabled: false`, run `dispatchyard migrate` as the owner role yourself before each upgrade.

## Tests

- [`tests/test-render.sh`](tests/test-render.sh): `helm lint` and `helm template` on every value set in
  `tests/`. Each good set renders and has the settings, pod security, probes, policies and migrate Job the
  chart promises; each bad set fails with the message its `# expect:` line gives.
- [`tests/test-install.sh`](tests/test-install.sh): installs the chart on a throwaway kind cluster, with
  Postgres over TLS and Dex, into a namespace that enforces the restricted level. It checks that the broker
  answers over TLS, sends people to sign in, refuses an MCP call with no token with 401, serves the machines'
  port and refuses a report there with no machine certificate, and runs as 65532 on a read-only root
  filesystem, then upgrades, which runs migrate again. It then upgrades to two brokers and runs the takeover
  drill, [`tests/takeover`](tests/takeover), inside the kind node: an agent asks for eight leases where the
  customer may hold two, releases each as it is granted, and the leading broker's pod is force-deleted after
  the third release. The log must show every lease granted and released exactly once, never more than two
  held at once, a new leader with a higher term, and a lease that new leader granted. Then it uninstalls.

The `chart` workflow runs both on changes to `deploy/`, `cmd/`, `internal/config/`, `internal/server/` and
itself, and nightly, with Helm and kind checked against their pinned SHA-256.

## Not supported yet

- **The node agent on Kubernetes.** The chart serves node agents but does not run them (P2-13).
- **The checkpoint copy and plugins on a cluster.** The render test checks what the chart writes for them; the
  install test does not run an object store or a plugin.
- **Brokers on different nodes.** The install test runs two brokers on one kind node, on a `ReadWriteOnce`
  volume; `ReadWriteMany` storage across nodes has not been tested.
- **Storage that needs `fsGroup`** for user 65532 to write the data volume: `fsGroup` can make the
  customers' key files in `keys_dir` group-readable, which the broker refuses.
- **A published chart or image.** Releases come later; set `image.tag` or `image.digest`.
