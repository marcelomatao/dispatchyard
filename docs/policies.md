# Policies in Cedar and Rego

A [rule](rules.md) can hold a policy in place of a fixed answer. Two plugins decide
by policies: `dispatchyard-cedar` by those in [Cedar](https://www.cedarpolicy.com),
and `dispatchyard-rego` by those in Rego, the language of
[Open Policy Agent](https://www.openpolicyagent.org). Each runs in a process of its
own, reads no files, reaches no network and needs no grants: all it sees is the
policy and one blocker at a time.

The agent wrote everything in a blocker but its own name and the time. A policy that
trusts what the question or the evidence says trusts the agent.

## Turn them on

Approve the one you want, or both, in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "cedar",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-cedar"
}
```

Then name each in the broker's settings as the plugin of its language:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "policy_plugins": "cedar=cedar, rego=rego"
}
```

With the Helm chart it is `plugins.policies: {cedar: cedar, rego: rego}`.

## Write one in Cedar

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

When a policy is put in, the plugin refuses:

- a text that is not Cedar, or over 20,000 characters;
- one that permits nothing;
- one that asks for what no request has: a field that `context` does not hold, another
  type of entity, another action, an agent in the place of the option, or text compared
  with a number. Cedar would take most of these for something that never matches, and a
  `forbid` with a slip in it would forbid nothing;
- one that takes over a second and a half to read, or over 160 MiB of memory.

One slip is left to you: `context has knd` is true of no blocker, so a `forbid` that asks
it first forbids nothing. Every blocker has every field, so no policy needs `has`.

Each call runs in a process of its own, which is ended when its time or memory is used
up. When that happens on a blocker, the policy chooses nothing, and it is not run again
for a minute.

When any part of a policy fails on a blocker, such as a sum that is too large, the
policy chooses nothing, even if another part permits an option. The part that failed
might have forbidden it.

## Write one in Rego

A policy is one module, in Rego v1, of the package `dispatchyard`. Its set `choose`
holds the options it chooses for the blocker in `input`. The option is chosen when it
is the only one in the set. With none, or several, the blocker waits for a person.

This one decides as the one above does:

```rego
package dispatchyard

choose contains "retry" if {
	input.agent == "build-bot"
	input.kind == "retry-flaky-test"
	[hour, _, _] := time.clock(time.parse_rfc3339_ns(input.raised_at))
	hour >= 9
	hour < 17
	not contains(input.question, "production")
}
```

`input` has `agent`, `kind`, `repo`, `question`, `holds_up` and `raised_at`, which are
strings, the time as RFC 3339 in UTC; `options`, an array of strings; and `evidence`, an
array of objects with `text`, `source` and `seen_at`.

When a policy is put in, the plugin refuses:

- a text that is not Rego v1, or over 20,000 characters;
- one of another package, or with no set `choose`;
- one that reads a field that `input` does not have, or leaves a variable unused;
- one that uses `input` whole, or picks its field by a variable, or reads `data`: a slip
  there could not be told. Name the fields, and use a rule by its own name;
- one that uses a function outside the plugin's list. The list has comparisons, `in`,
  `count`, `sum`, `min`, `max`, `+`, `-` and the set operators, the tests and cuts of
  strings, `regex.match`, `object.get`, the type tests and the functions that read a time
  that is given. None reaches the network, the environment or the clock, and none makes a
  text longer;
- one that takes over a second and a half to read, or over 160 MiB of memory.

Each call runs in a process of its own, which is ended when its time or memory is used
up. When that happens on a blocker, the policy chooses nothing, and it is not run again
for a minute. When a function fails, such as on a time that is none, it chooses nothing
either.

One slip is left to you: what you give a function of your own is not checked inside it,
nor is the name given to `object.get`. In `bad(e) if e.txt == "x"`, called with a piece of
evidence, nothing says that the field is `text`, so `not bad(e)` always holds.
