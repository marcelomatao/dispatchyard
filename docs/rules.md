# Rules

A rule answers one kind of blocker in one repository, at once and the same way
every time. Rules answer level A only, and each was confirmed by a person.

## What a rule covers

A blocker is covered when all of these hold:

- it is of level A;
- the agent named a `kind` and a `repo` when it raised it, and they are the rule's,
  letter for letter;
- it offers exactly the rule's options, in any order.

The answer is signed by the broker as the rule's, with its id and version, so
nobody can take it for a person's.

## Add rules

On the board, open **Rules** and paste a rule file under **Add rules**:

```json
{
  "rules": [
    {
      "kind": "retry-flaky-test",
      "repo": "acme/shop",
      "options": ["retry", "stop"],
      "answer": "retry",
      "reason": "One more run is cheap."
    }
  ]
}
```

| Field     | Meaning                                                               |
|-----------|-----------------------------------------------------------------------|
| `kind`    | the kind of blocker: 1 to 64 lower-case letters, digits and `-`       |
| `repo`    | the repository, as agents name it                                     |
| `options` | every option the blocker offers, 2 to 10                              |
| `answer`  | the option to answer with                                             |
| `policy`  | in place of `answer`: the policy that chooses the option, below       |
| `reason`  | shown with the answer; it can be left out                             |

No text may hold control characters or Unicode format characters, such as a
zero-width space, since the page would not show them. A policy may have line
breaks and tabs.

From a terminal, `dispatchyard rules propose FILE` does the same, and
`dispatchyard rules list`, `show`, `confirm`, `reject`, `rollback` and `remove` do
what the page's buttons do. Each of the last four takes the version that you read,
as `--version N`. The [admin API](reference/admin-api.md) has a call for each.

Rules that the file does not name stay as they are. A rule for a kind and
repository that has one already is a new version of it.

## Let a policy choose

Where the answer depends on who asks or on what, a rule can hold a policy
instead of an answer:

```json
{
  "kind": "retry-flaky-test",
  "repo": "acme/shop",
  "options": ["retry", "stop"],
  "policy": {"language": "cedar", "text": "THE POLICY"}
}
```

A policy plugin reads the language. It is given the policy and the blocker (the
agent, kind, repository, question, options and evidence), and it returns one of
the options or none. The broker checks a policy with its plugin before anyone is
asked to confirm it, and a person confirms its text like any other rule. When the
policy chooses nothing or fails, the blocker waits for a person. When it
fails, the broker's log says which plugin it was and the gRPC code, and not the
plugin's own message.

A plugin has two seconds for each call. When it does not answer, the blocker stays
open on the board, and the broker asks again every few seconds until the policy
decides or a person answers. The broker does not start a plugin again when its
process has ended: restart the broker then. Rules with an answer of their own go on
without it.

While a rule with a policy is in force, the [judgment agent](judgment.md) is given
no blocker of its kind and repository, whatever the blocker's level and options.
What the policy does not decide, people do.

Approve the plugin in the [plugins file](plugins.md), then name each language's
plugin in the settings:

```json
{"policy_plugins": "cedar=PLUGIN"}
```

With the Helm chart, it is `plugins.policies: {cedar: PLUGIN}`. Each release has a
plugin for Cedar and one for Rego ([how to write a policy](policies.md)). To write a
plugin for another language, serve
[`dispatchyard.plugin.policy.v1`](../api/dispatchyard/plugin/policy/v1/policy.proto)
and run the contract suite `contract.Policy` against it.

## Rules that the broker proposes

When people give three blockers of the same kind, repository and options the
same answer in a row, the rule for it waits on the same page, with the three
questions and links to them.

## Who does what

Nothing answers until a person confirms it.

| Action                                | Operator, level A and up | Admin |
|---------------------------------------|--------------------------|-------|
| Propose, reject or remove a rule      | yes                      | yes   |
| Confirm a rule, or roll it back       | yes                      | no    |

Admins answer no blockers, so they put no rule in force either. This holds for an
admin who is an operator as well.

## When a rule is wrong

- **Overrule an answer** on the blocker's page, or with `dispatchyard blockers overrule`. When people have overruled two
  answers of a version, it stops, and the page shows it under **Stopped**.
- **Roll back** puts the version before the last one back in force.
- **Remove** ends the rule.

Every button is for the version that the page shows. If the rule changed since the
page was opened, nothing is recorded, and the board asks to open the rules again.

After any of these, the broker proposes the rule again only from answers that
people gave since. Every step is an event with who took it.
