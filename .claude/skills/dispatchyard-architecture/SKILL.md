---
name: dispatchyard-architecture
description: >-
  What Dispatchyard is and the boundaries its code must keep: one Go binary, an
  append-only event log as the source of truth, local mode on SQLite and cluster
  mode on Postgres, MCP for agents, a gRPC admin API, CloudEvents, plugins as
  separate processes, and security from checked identities and signed records. Use
  before designing or changing any Dispatchyard package, API, storage, plugin or
  security path.
---

# Dispatchyard architecture

Dispatchyard is a broker between many AI agents and what they compete for: machines,
model accounts and people's attention. It does three jobs and nothing else:

1. **Leases.** An agent asks before a heavy step and gets a lease only when a machine
   or model account has room.
2. **Blockers.** A stuck agent raises a blocker; the broker answers it from a
   confirmed rule when it can, otherwise routes it to the lowest level allowed to
   answer (a small judgment model, a manager agent, a person), and returns a signed
   answer.
3. **The board.** A live page of leases, queues, blockers and machines, where people
   answer.

It never runs agents, plans their work or writes code.

The design is still under review. When this skill, the design documents and the code
disagree, stop and ask before building on either side.

## The rules every change keeps

1. **The log is the truth.** Every change is an event appended to one hash-chained,
   append-only log. The board, queues, quotas and learned values are views rebuilt
   from it. No state that matters lives only in memory or in a model's context. A
   feature that needs new state adds an event type and a view, never a mutable side
   table that the log does not explain.
2. **One binary, two modes, same behaviour.** Local mode: one process, SQLite
   (modernc.org/sqlite, pure Go, no cgo), no network port, stdio or a user-only
   socket. Cluster mode: two or more brokers on Postgres (pgx), one leader runs the
   scheduler and learning loops, the others stand by; a node agent per machine.
   The MCP tools, admin API and log format are identical in both, and a local log
   can be replayed into Postgres. Storage code sits behind one interface with both
   backends passing the same test suite.
3. **Interfaces.** Agents use MCP (the official Go SDK), with eight tools: register,
   heartbeat, request_lease, release, raise_blocker, wait_for_answer, answer,
   subscribe. People and tools use a gRPC admin API (with a JSON gateway and an
   OpenAPI file) and a CloudEvents stream. Changing any of these is a contract change:
   version it and cover it with a contract test.
4. **Plugins are separate processes over gRPC**, each declaring what it needs, approved
   by an admin, and passing the shared plugin contract suite. Kinds: agent protocol,
   runner, model account, notifier, identity provider, secrets vault, storage. A
   plugin never reads the broker's memory or the log beyond its grant.
5. **Only the broker writes answers.** Agents, plugins and the judgment model propose;
   the broker checks, signs and records. Clients verify the signature before acting.
6. **The judgment model has no tools,** no network and no files. It sees one
   customer's blockers in marked data fields, and code checks every proposal's level
   and shape.
7. **The node agent measures and caps; it never runs commands and never kills a
   step.** An agent's own figures never set a cap.
8. **The broker never holds model keys.** The vault plugin issues a short-lived key
   per lease.
9. **Customers are isolated.** Every record carries a customer id; Postgres
   row-level security enforces it; keys, quotas, rules and learned values are per
   customer.
10. **Safe defaults.** Local mode opens no port. Cluster mode refuses to start
    without TLS and sign-in. Plugins start with no permissions. A setting can only make
    security stricter. Text from agents is data, never instructions.
11. **Learning is plain statistics in Go** (percentiles, Thompson sampling), writes
    proposed values as events, and every proposed rule needs a person's confirmation.
    Every learned value can be rolled back.

## Where code goes

The package layout is decided in the implementation plan. Until then, follow these
defaults: `cmd/dispatchyard` holds only wiring; domain logic lives in `internal/`
packages named after what they do (`lease`, `blocker`, `eventlog`, `scheduler`), each
with no knowledge of transport; transports (MCP, gRPC, the board) are thin adapters
over the domain; storage backends implement one interface declared by its consumer.

## Identity

People: the OS user locally, OpenID Connect in cluster mode. Agents: OAuth 2.1
audience-bound tokens, as the MCP authorization spec requires. Machines: short-lived
certificates from a one-time join code, mutual TLS, SPIFFE identities. TLS 1.3.
