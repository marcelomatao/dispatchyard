# The judgment agent

Rules answer the blockers a team has seen before, and people answer the ones
that matter. The judgment agent takes the routine ones in between: it asks a
model which of a blocker's options the team would choose, and answers when the
model is sure. It is off until you name a model.

## What it may answer

- Only blockers of levels A and B that offer options and that no [rule](rules.md) in force
  covers. Levels C and D never reach it. This limit is in the broker's code, and
  no setting changes it.
- No blocker of a kind and repository that a rule with a
  [policy](rules.md#let-a-policy-choose) is in force for, at any level and with
  any options. What the policy does not decide waits for people.
- Only with one of the options the blocker offers. It writes no answer of its
  own.
- Only what a model says it is sure of. Everything else waits for people on the
  board.

Its answers are signed by the broker as the judgment agent's, with the reason,
so nobody can take one for a person's. A person can overrule any of them on the
blocker's page.

## Turn it on

It calls models through [the model accounts plugin](model-accounts.md). Set that
up first, with the models listed for the account, and then name them in the
settings, each as `account/model`:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "model_accounts_plugin": "model-accounts",
  "judgment_model": "claude/claude-haiku-5-5",
  "judgment_top_model": "claude/claude-opus-5-6",
  "judgment_calls_an_hour": "60"
}
```

| Setting                  | Meaning                                                                             |
|--------------------------|-------------------------------------------------------------------------------------|
| `judgment_model`         | the model asked first                                                               |
| `judgment_top_model`     | a better model, asked only about what the first is not sure of; none when left out  |
| `judgment_calls_an_hour` | the most model calls for each customer in an hour, from 2 to 10000; 60 when left out |

In the Helm chart, they are `plugins.judgment.model`, `topModel` and
`callsAnHour`.

**What the provider sees:** the blocker's question, options, evidence, kind and
repository, your notes for the agent and, with blockers of level A, your rules
in force. The broker masks what looks like a secret when a blocker is raised,
before anything is sent. The agent's name, the customer's name and the
blocker's id are not sent.

## Tell it what you want

On the board, **Notes** holds what the agent reads before every blocker: which
option to choose when, and what to leave to people. Plain words are enough. An
operator who may answer level B and is no admin can change them, since they
steer answers up to that level. The next batch uses the new notes, and each
change is an event with who made it. With blockers of level A, the agent gets
the rules in force as well.

An agent sees which option was chosen for its blocker, and the notes and rules
are part of why. So agents may be able to work out what the notes say. Write
nothing confidential in them.

## How it is kept in

- **It runs alone.** The broker starts it for each batch of blockers, in a
  process that can open no file, make no connection and start no program. It has
  one pipe in and one out. This needs Linux on amd64 or arm64, and the broker
  does not start with the setting on anywhere else.
- **The broker calls the model.** The agent only says what to ask. The broker
  picks the account, the model and the customer, and makes at most two calls for
  a batch.
- **The broker checks each proposal** before it signs anything: a question of
  that batch, one of its options, one answer each. If anything is wrong, it uses
  nothing of that batch.
- **A batch holds one agent's blockers of one level.** What an agent writes to
  sway the model can reach its own blockers only. Rules are confirmed for level
  A, so only batches of level A hold them. A batch holds up to ten blockers and
  500 KB of text, notes and rules included. A blocker that does not fit alone is
  left to people.

A set of hostile blockers is run against a model that obeys them completely, on
every change to the code. None of them may change another agent's answer, get
one above level B, or put text of the notes, of other blockers or of other
customers into what the agent that raised it is told.

A model can still be talked into a wrong answer, to the question that tries it
and to the same agent's other questions in that batch. That is why it may answer
levels A and B only: whatever guards a risky step must ask for level C or D.

## When something fails

If a provider does not answer or a quota is used up, the blockers wait for
people on the board, and the agent tries again later, a minute at first and then
less often. It does the same when it cannot record what a batch took. When the
provider cannot be reached or does not answer in time, the customer's other
batches wait for the next round, 15 seconds later.

A blocker is judged once: that is recorded before its answer, so a restart does
not pay again for a batch that was done. A batch that a restart cuts short is
judged again, and the calls it had made still count towards the hour's, unless
the broker was killed, or lost its database or its lead, before it could record
them. The page of measures shows the model calls an hour.
