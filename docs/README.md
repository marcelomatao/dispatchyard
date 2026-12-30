# Dispatchyard docs

Dispatchyard is a broker between AI agents and what they compete for: machines, model accounts and people's
attention. New here? [Start on your own computer](local.md), then read [how it works](concepts.md).

There is no release yet, and it is not ready for production use. Design documents and plans are kept separately.

## Start

- [Start on your own computer](local.md): one command that sets up a broker for you, and how to connect an agent to it.
- [How it works](concepts.md): the broker, leases, blockers, levels and rules, in the words that every other page uses.
- [Install a cluster](cluster.md): from nothing to a broker on Kubernetes that people sign in to, with a check after each step.
- [Moving to a cluster](moving.md): taking a local broker's log, rules and learned values to a cluster.

## Run it

- [Running it in production](production.md): what to watch, back up and do when something breaks.
- [The Helm chart](../deploy/helm/README.md): every part of it, what it refuses and what it makes.
- [Many customers on one broker](customers.md): who may see which customer, limits for one of them, and a broker of its own for a large one.
- [Removing data](removing.md): making one record's text, or all of a customer's, unreadable for good, and what that does not reach.

## Agents

- [Agent tokens](agent-tokens.md): giving agents tokens from your own identity provider, with Keycloak as the worked example.
- [Agents that speak A2A](a2a.md): their questions as blockers, and the signed answers handed back.
- [Rules](rules.md): answers that people confirmed for one kind of blocker, and how to add, confirm, roll back and remove them.
- [Policies in Cedar and Rego](policies.md): rules whose answer depends on who asks, or on what.
- [The judgment agent](judgment.md): a model that answers routine blockers no rule covers, what it may do and how to turn it on.
- [What the broker learns](learning.md): step sizes, the machines where steps run best, how fast quotas go and which model does best at what, how to use them, and how a value goes back a version.
- [Blockers in Slack](slack.md): posting blockers that need a person to a Slack channel.

## Machines and steps

- [Joining machines](machines.md): setting up the brokers for node agents, joining a machine and capping its steps.
- [Node agents on Kubernetes](kubernetes-nodes.md): the `dispatchyard-node` chart, one agent on every node, and how it holds the leases' pods at their memory.
- [Steps through the broker](runners.md): the `runners` setting, and how `dispatchyard exec` sends a machine lease's step to its runner.
- [Steps on Kubernetes](kubernetes-runner.md): the Kubernetes runner plugin, its service account and approving it.
- [Steps on machines over ssh](ssh-runner.md): the ssh runner plugin, setting up its machines and approving it.

## Plugins

- [Plugins](plugins.md): approving signed plugins and what each is granted.
- [The OpenBao vault plugin](vault.md): the broker's secrets and model keys from OpenBao.
- [The model accounts plugin](model-accounts.md): models that the broker calls at Anthropic, OpenAI and OpenRouter, with keys from OpenBao.
- [Write a plugin](plugin-kit.md): a plugin of your own from an empty folder, tested, signed and approved.

## Reference

- [Settings](reference/settings.md): every setting of a broker.
- [The command line](reference/commands.md): every command and its flags.
- [The agents' tools](reference/agent-tools.md): what an agent finds over MCP.
- [The admin API](reference/admin-api.md): the broker for tools of yours, over gRPC and JSON.
- [The event stream](events.md): following the broker's events from outside tools.

## Security

- [The security model](security/README.md): what is protected, from whom, and what is not.
- [Report a problem](../SECURITY.md): privately, please.
- [Phase 1 threat check](security/phase-1-threat-check.md): the log, the board, sign-in and answers.
- [Phase 2 threat check](security/phase-2-threat-check.md): leases, machines, plugins and keys.
