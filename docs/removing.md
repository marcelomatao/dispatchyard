# Removing data

A person may ask you to remove what your records say of them, and the law may require
it. Dispatchyard's log is never changed, so it removes text by destroying the key that
opens it. The events and the hash chain stay, and nobody can read the text again.

## What you can remove

- **One record:** a blocker with its answers (`blk_...`), a rule with all its versions
  (`rul_...`) or one version of the notes for the judgment agent (`notes-N`).
- **Everything a customer's log says**, for a customer who leaves.

```
dispatchyard log remove --config dispatchyard.json --customer acme --record blk_ABC --by ana@example.com
dispatchyard log remove --config dispatchyard.json --customer acme --everything --by ana@example.com
```

Run it where the broker's settings and keys are, such as in a broker's pod. For a local
broker, stop it first and give `--data-dir` instead. The command first looks that the
customer's key is there and can be changed, and fails with nothing done when it is not. A
removal that is cut short after that is finished by the running broker, for every customer
in `dispatchyard customers list`.

Nobody can undo a removal. A customer whose everything was removed gets no new key, so
nothing with a text can be recorded for them again. So `--everything` asks you to type the
customer's id once more. In a script, give it as `--confirm acme`.

The log records what was removed and when, as done by the operator: whoever has the
broker's keys can do it. The name in `--by` is recorded as you give it, and nobody checks
it.

## What a removal does not reach

- **Backups of the keys folder** made before the removal still open the text. Delete
  them, and make a new backup.
- **What you moved.** After a [move](moving.md), the old broker's data folder and the
  export with its transfer key hold the log and the keys as they were then. Delete them.
- **Copies in other records.** Each record is removed by itself, and another may repeat
  what it said:
  - the answers a rule gave hold its reason, each in its own blocker;
  - a rule proposed from the answers to a blocker holds its options and the answer;
  - an older or newer version of the notes may hold the same sentences;
  - an answer, a rule or a note may repeat in other words what someone read elsewhere.

  `log remove` ends with the ids of the records of the first three kinds. Read them, and
  remove those that should go too. The last kind only a person can find.
- **What left the broker**, such as a blocker posted to Slack or a question sent to a
  model's provider.
- **What the log keeps in the clear:** the names of agents, their owners and the people
  who answered, repositories, the commands of steps, kinds of blocker and all times. Keep
  personal data out of commands and names.
- **The signature of an answer**, which the log keeps with a hash of the blocker. Neither
  can be turned back into text, but someone with the log and the broker's public key can
  check a guess. A guess at the answer alone is enough for the signature, so an answer
  that was one of a few options can be found. For the hash, a guess must be right in every
  word of the blocker: its question, what it holds up, its options and its evidence.
- **A customer whose key an early build made**, before records had keys of their own.
  For such a customer only `--everything` works.

## How it works

Each customer has a tree of keys, and every record's key is a leaf of it. The keyring
keeps the root. To remove a record it keeps, in the root's place, the branches beside
that leaf's path: every other record's key still comes from one of them, and the removed
one's from none. This adds about 1.5 KB to the customer's key file for each removal,
which has room for some 2,500 of them.
