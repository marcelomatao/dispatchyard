# Dispatchyard docs

User docs, built into the docs site. Design documents and plans are kept separately.

- [Start on your own computer](local.md): one command that sets up a broker for you, and how to connect an agent to it.
- [The event stream](events.md): following the broker's events from outside tools.
- [Agent tokens](agent-tokens.md): giving agents tokens from your own identity provider, with Keycloak as the worked example.
- [Joining machines](machines.md): setting up the brokers for node agents, joining a machine and capping its steps.
- [Plugins](plugins.md): approving signed plugins and what each is granted.
- [Write a plugin](plugin-kit.md): a plugin of your own from an empty folder, tested, signed and approved.
- [The OpenBao vault plugin](vault.md): the broker's secrets and model keys from OpenBao.
- [The model accounts plugin](model-accounts.md): models that the broker calls at Anthropic, OpenAI and OpenRouter, with keys from OpenBao.
- [Many customers on one broker](customers.md): who may see which customer, limits for one of them, and a broker of its own for a large one.
- [Moving to a cluster](moving.md): taking a local broker's log, rules and learned values to a cluster.
- [Removing data](removing.md): making one record's text, or all of a customer's, unreadable for good, and what that does not reach.
- [Rules](rules.md): answers that people confirmed for one kind of blocker, and how to add, confirm, roll back and remove them.
- [The judgment agent](judgment.md): a model that answers routine blockers no rule covers, what it may do and how to turn it on.
- [What the broker learns](learning.md): step sizes, the machines where steps run best, how fast quotas go and which model does best at what, how to use them, and how a value goes back a version.
- [Agents that speak A2A](a2a.md): their questions as blockers, and the signed answers handed back.
- [Blockers in Slack](slack.md): posting blockers that need a person to a Slack channel.
- [Steps on machines over ssh](ssh-runner.md): the ssh runner plugin, setting up its machines and approving it.
- [Steps on Kubernetes](kubernetes-runner.md): the Kubernetes runner plugin, its service account and approving it.
- [Node agents on Kubernetes](kubernetes-nodes.md): the `dispatchyard-node` chart, one agent on every node, and how it holds the leases' pods at their memory.
- [Steps through the broker](runners.md): the `runners` setting, and how `dispatchyard exec` sends a machine lease's step to its runner.
