# Contributing

Thanks for your interest in Dispatchyard. The project is a pre-release preview, so the most useful contributions right now are issues and discussion.

**Pull requests from outside contributors wait for now.** The contributor agreement's final text is not settled yet, so outside code is not accepted until it is. Issues, bug reports and questions are welcome today.

Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## Contributor agreement

The current agreement is the Developer Certificate of Origin; it may change before outside pull requests open. Every commit in a pull request must be signed off under the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off you certify that you wrote the change, or otherwise have the right to submit it under the project's license. Add the line with `git commit -s`, which writes:

```
Signed-off-by: Your Name <your@email.example>
```

The email must match the commit's author. A check on every pull request (`scripts/check-dco.sh`) refuses commits without it. Only pull requests opened by the repository's owner or by Dependabot are exempt. To sign off commits you already made: `git rebase --signoff main`.

## Before you send a change

- Open an issue first for anything bigger than a small fix, so we can agree on the approach.
- Keep each pull request to one change, with tests.
- Never commit secrets, keys, tokens or local data files. The `.gitignore` covers the common ones, but check your diff.
- Report security problems privately, as described in [SECURITY.md](SECURITY.md), not in an issue or pull request.
