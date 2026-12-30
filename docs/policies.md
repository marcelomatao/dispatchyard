# Policies in Cedar

A [rule](rules.md) can hold a policy in place of a fixed answer. The plugin
`dispatchyard-cedar` decides by policies written in
[Cedar](https://www.cedarpolicy.com). It runs in a process of its own, reads no
files, reaches no network and needs no grants: all it sees is the policy and one
blocker at a time.

## Turn it on

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "cedar",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-cedar"
}
```

Then name it in the broker's settings as the plugin of its language:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "policy_plugins": "cedar=cedar"
}
```

With the Helm chart it is `plugins.policies: {cedar: cedar}`.

## Write one

The plugin asks the policy about each option of the blocker in turn: may this
agent have this option as the answer? The option is chosen when it is the only one
the policy permits. When it permits none, or several, the blocker waits for a
person.

This one answers `retry` to one agent, in working hours, for one kind of blocker:

```cedar
permit(
  principal == Agent::"build-bot",
  action == Action::"answer",
  resource == Option::"retry"
) when {
  context.kind == "retry-flaky-test" &&
  context.raised_at.toTime() >= duration("9h") &&
  context.raised_at.toTime() < duration("17h")
};

forbid(principal, action, resource) when {
  context.question like "*production*"
};
```

| In a policy | What it is |
|---|---|
| `principal` | the agent that raised the blocker, `Agent::"NAME"` |
| `action` | always `Action::"answer"` |
| `resource` | the option asked about, `Option::"TEXT"` |
| `context` | `kind`, `repo`, `question` and `holds_up`, which are strings; `options`, a set of strings; `raised_at`, a datetime in UTC; and `evidence`, a set of records with `text`, `source` and `seen_at` |

The agent wrote everything but its name and the time. A policy that trusts what the
question or the evidence says trusts the agent.

When a policy is put in, the plugin refuses:

- a text that is not Cedar, or over 20,000 characters;
- one that permits nothing;
- one that names an entity of another type or another action. Cedar would take
  it for something that never matches, and a `forbid` with a slip in it would forbid
  nothing.

When any part of a policy fails on a blocker, such as one that reads a field that is
not there, the policy chooses nothing, even if another part permits an option. The
part that failed might have forbidden it.
