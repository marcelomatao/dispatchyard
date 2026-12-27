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
| `reason`  | shown with the answer; it can be left out                             |

Rules that the file does not name stay as they are. A rule for a kind and
repository that has one already is a new version of it.

The broker proposes rules too. When people give three blockers of the same kind,
repository and options the same answer in a row, the rule for it waits on the
same page, with links to the three.

## Who does what

Nothing answers until a person confirms it.

| Action                                | Operator, level A and up | Admin |
|---------------------------------------|--------------------------|-------|
| Propose, reject or remove a rule      | yes                      | yes   |
| Confirm a rule, or roll it back       | yes                      | no    |

Admins answer no blockers, so they put no rule in force either. This holds for an
admin who is an operator as well.

## When a rule is wrong

- **Overrule an answer** on the blocker's page. When people have overruled two
  answers of a version, it stops, and the page shows it under **Stopped**.
- **Roll back** puts the version before the last one back in force.
- **Remove** ends the rule.

Every button is for the version that the page shows. If the rule changed since the
page was opened, nothing is recorded, and the board asks to open the rules again.

After any of these, the broker proposes the rule again only from answers that
people gave since. Every step is an event with who took it.
