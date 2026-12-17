# Contributing

Thanks for your interest in Dispatchyard. The project is at the design stage, so the most useful contributions right now are issues and discussion.

## Contributor agreement

Every commit in a pull request must be signed off under the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off you certify that you wrote the change, or otherwise have the right to submit it under the project's license. Add the line with `git commit -s`, which writes:

```
Signed-off-by: Your Name <your@email.example>
```

The email must match the commit's author. A check on every pull request (`scripts/check-dco.sh`) refuses commits without it. To sign off commits you already made: `git rebase --signoff main`.

## Before you send a change

- Open an issue first for anything bigger than a small fix, so we can agree on the approach.
- Keep each pull request to one change, with tests.
- Never commit secrets, keys, tokens or local data files. The `.gitignore` covers the common ones, but check your diff.
- Report security problems privately, as described in [SECURITY.md](SECURITY.md), not in an issue or pull request.
