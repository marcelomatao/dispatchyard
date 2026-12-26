# Install a cluster

This takes you from nothing to a broker on Kubernetes that people sign in to and one agent uses. Every step has a
check, so you see at once where something is wrong. To try Dispatchyard alone first, [start on your own
computer](local.md): it takes a minute.

## What you need

- A Kubernetes cluster, with `kubectl` and Helm, and a network plugin that enforces NetworkPolicies.
- Postgres 16 or later that offers TLS, and a superuser's access to it once.
- A sign-in provider for people that speaks OpenID Connect and puts their groups in the ID token.
- An OAuth server that gives agents tokens. [Agent tokens](agent-tokens.md) has Keycloak as an example, and
  Keycloak can be both.
- An https address for the broker, such as `https://dy.example.com`, and a certificate for it.
- The `dispatchyard` program on your own machine, to make keys: see [Install](local.md#install).

There is no release yet, so there is no image to pull either. Until then, build one from the repository
and push it to a registry of yours:

```sh
mkdir -p build/linux/amd64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o build/linux/amd64/dispatchyard ./cmd/dispatchyard
docker buildx build --platform linux/amd64 -f deploy/container/Dockerfile -t registry.example.com/dispatchyard:dev --push build
```

## 1. Make the namespace and the database

```sh
kubectl create namespace dispatchyard
kubectl label namespace dispatchyard pod-security.kubernetes.io/enforce=restricted
```

As Postgres's superuser, with two passwords of your own:

```sql
CREATE ROLE dispatchyard_owner LOGIN PASSWORD '...';
CREATE ROLE dispatchyard_app LOGIN PASSWORD '...';
CREATE DATABASE dispatchyard OWNER dispatchyard_owner;
\connect dispatchyard
CREATE SCHEMA dispatchyard AUTHORIZATION dispatchyard_owner;
```

The owner sets up the tables. The broker connects as the other role, which can read and add to the log and
change nothing in it.

**Check:** `psql "host=postgres.example.com dbname=dispatchyard user=dispatchyard_app sslmode=verify-full"`
connects.

## 2. Make the keys

```sh
umask 077
head -c 32 /dev/urandom > master.key
head -c 32 /dev/urandom > answer.key
dispatchyard keys checkpoint --out cp1.key
```

Put a copy of all of them, with `cp1.pub`, where you keep things that must not be lost.
**Without `master.key` nobody can read a question, an answer or a rule again.**

```sh
kubectl -n dispatchyard create secret generic dispatchyard-keys \
  --from-file=master.key --from-file=answer.key --from-file=cp1.key
kubectl -n dispatchyard create secret tls dispatchyard-tls --cert broker.crt --key broker.key
kubectl -n dispatchyard create secret generic dispatchyard-postgres-app --from-literal=password='...'
kubectl -n dispatchyard create secret generic dispatchyard-postgres-owner --from-literal=password='...'
kubectl -n dispatchyard create secret generic dispatchyard-postgres-ca --from-file=ca.crt
```

## 3. Register the broker for sign-in

At your sign-in provider, make a client for a web application:

- its redirect address is `https://dy.example.com/auth/callback`;
- its ID tokens hold the person's groups, in a claim called `groups`;
- it has a client secret:

```sh
kubectl -n dispatchyard create secret generic dispatchyard-oidc --from-literal=client-secret='...'
```

Then set up [tokens for agents](agent-tokens.md#set-it-up), with one client for a first agent.

## 4. Write the values

`my-values.yaml`, with your own names and addresses:

```yaml
image: {repository: registry.example.com/dispatchyard, tag: dev}
publicURL: https://dy.example.com
tls: {secretName: dispatchyard-tls}
oidc:
  issuer: https://id.example.com
  clientID: dispatchyard
  clientSecret: {secretName: dispatchyard-oidc}
roles:
  groups:
    - {group: dy-admins, roles: [admin]}
    - {group: dy-operators, roles: [operator], max_level: D}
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

The network policies let in and out only what you list, so a wrong address there shows as a timeout. The
[chart's own page](../deploy/helm/README.md) has every part, and what it refuses.

### Roles

| Role | What it may do |
|---|---|
| `viewer` | see the board |
| `operator` | see the board, and answer blockers up to its `max_level`, `A` to `D` |
| `admin` | manage agents, customers and machines; it never answers a blocker, whatever other role the person has |
| `auditor` | read the log and the records of who did what |

A group's roles count for every customer, or only for those it lists under `customers`
([many customers](customers.md#say-who-may-see-what)). Someone in no listed group can sign in and see nothing.

## 5. Install

```sh
helm install dispatchyard deploy/helm/dispatchyard -n dispatchyard -f my-values.yaml --wait
```

If Helm refuses, the message says which value is missing. If it times out, the pod's log says why the broker does
not start, and lists everything wrong at once:

```sh
kubectl -n dispatchyard logs job/dispatchyard-migrate
kubectl -n dispatchyard logs deploy/dispatchyard
```

**Check:** `curl https://dy.example.com/v1/health` answers, and `https://dy.example.com` sends you to sign in and
then shows the board.

## 6. Connect the agent

The agent gets its token from your provider and sends it to `https://dy.example.com/mcp`.
[Agent tokens](agent-tokens.md) shows the calls, and [the agents' tools](reference/agent-tools.md) what it finds
there.

**Check:** the board's Agents page shows the agent once it registers.

## 7. Give it room

An agent can raise blockers now. For leases, the broker needs to know what there is room on:

- **Kubernetes nodes:** [the node agent's chart](kubernetes-nodes.md), then
  [the runner](kubernetes-runner.md) that runs steps as jobs there.
- **Other machines:** [join each one](machines.md), and run steps on it from the agent, or
  [over ssh](ssh-runner.md).
- **Model accounts:** [the vault](vault.md), which gives each call a key that works only for as long as its lease.

Before people rely on it, read [Running it in production](production.md).
