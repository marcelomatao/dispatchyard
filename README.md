# Dispatchyard

[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/marcelomatao/dispatchyard/badge)](https://securityscorecards.dev/viewer/?uri=github.com/marcelomatao/dispatchyard)

Dispatchyard is an open-source agent broker. It sits between many AI agents and the things they compete for: machines, model accounts and people's attention.

- **Leases.** An agent asks for room before a heavy step, and gets it only when a machine or model account can fit the step.
- **A blockers board.** A stuck agent raises a question; rules answer what they can, and the rest goes to the lowest level allowed to answer, with a signed answer pushed back to the agent.
- **Learning.** Step sizes, model choice and rules are learned from the broker's own event log, and a person confirms every rule.

Agents connect through the Model Context Protocol (MCP), so any runtime that speaks MCP can join. People see everything on a live board.

It runs as one Go binary: on a laptop with a single data file, or on a cluster with broker servers on Postgres and a small node agent on every machine.

![Dispatchyard in the middle, connected to agents, people and other tools on one side, and to machines, model providers, a secrets vault and a sign-in provider on the other](docs/images/overview.png)

*The full design. [Status](#status) lists what exists today, and [the docs](docs/README.md) say how to use it.*

## Status

Pre-release preview. There is no release yet, and Dispatchyard is not ready for production use. No outside security review has been done; the threat checks of the [first](docs/security/phase-1-threat-check.md) and [second](docs/security/phase-2-threat-check.md) phases list the known open items.

**Local mode trusts one user.** On a laptop, any program that runs as the user who owns the broker's sockets acts as that user, the operator, and can answer any blocker, level D included. Run an agent you do not trust as another operating system user, which cannot reach the sockets, or use cluster mode, where agents sign in with their own tokens.

What exists today:

- **The event log:** its hash chain and signed checkpoints, on SQLite (local mode) and Postgres (cluster mode).
- **The blockers board:** the MCP tools, the live board with sign-in for people, and signed answers.
- **Rules:** answers to routine questions that a [person confirmed](docs/rules.md), and a [small model](docs/judgment.md) for what no rule covers, both off until you turn them on.
- **Learning:** [step sizes, machines, quotas and models](docs/learning.md) from the broker's own log, each used only where you say so.
- **Leases:** room on [machines](docs/machines.md) and model accounts, granted and taken back by the broker, with a node agent on each machine that reports its room and holds each step at its memory.
- **Plugins:** a [vault](docs/vault.md) that steps get model keys from, [runners](docs/runners.md) over ssh and on Kubernetes, [Slack](docs/slack.md) messages, [agents that speak A2A](docs/a2a.md), and rules written in [Cedar or Rego](docs/policies.md). Each is a signed program of its own, run in a sandbox on Linux.
- **Ways in:** the admin API, the command line, the [event stream](docs/events.md), the Go SDK and the Python and TypeScript clients.
- **Helm charts:** one for the brokers, with a standby that takes over, and one for the [node agents](docs/kubernetes-nodes.md).

Still to come: an outside security review, and the first release.

## Try it

```bash
go build ./cmd/dispatchyard
./dispatchyard up
```

`up` sets up a broker for you in `~/.dispatchyard`, runs it, and says how to connect an agent. [Start on your own computer](docs/local.md) has the rest, and [Install a cluster](docs/cluster.md) is for a team.

All of [the docs](docs/README.md) are also a site: `go run ./scripts/docsite -out site` makes it.

To work on the code, read [AGENTS.md](AGENTS.md) and run `make hooks` once per clone.

## Develop

You need Go and Docker. From a clean checkout:

```bash
make hooks                     # the git hooks, once per clone
make pg-up                     # a throwaway Postgres 18 on 127.0.0.1:55432 (container dy-pg)
export DISPATCHYARD_TEST_POSTGRES_DSN='postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable'
make check                     # every test layer, in order
```

Or in two commands: `make setup` (the hooks and the Postgres), then
`eval "$(make -s pg-env)" && make check`. `make pg-down` stops the Postgres and drops its data. `make help` lists every target,
including one per test layer. The static layer also runs golangci-lint and govulncheck
when they are installed; CI installs the versions pinned in
[.github/workflows/harness.yml](.github/workflows/harness.yml).

## Releases

No version has been released yet. Once one is, each version tag publishes archives for Linux and macOS on amd64 and arm64, Debian, RPM and Arch packages, an SPDX
components list (SBOM) per archive, the admin API's OpenAPI file, and a multi-arch image
at `ghcr.io/marcelomatao/dispatchyard`. `checksums.txt` lists every file and is signed
with [Sigstore](https://www.sigstore.dev/) by the release workflow; the image is signed
by digest. Both also carry a signed SLSA build provenance. Verify with
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/) v3:

```bash
TAG=v0.1.0   # the release you downloaded
ID="https://github.com/marcelomatao/dispatchyard/.github/workflows/release.yml@refs/tags/$TAG"
ISSUER=https://token.actions.githubusercontent.com

# Next to checksums.txt, checksums.txt.sigstore.json and your archive:
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$ID" --certificate-oidc-issuer "$ISSUER"
sha256sum --check --ignore-missing checksums.txt

# The image, and its provenance:
cosign verify "ghcr.io/marcelomatao/dispatchyard:$TAG" \
  --certificate-identity "$ID" --certificate-oidc-issuer "$ISSUER"
cosign verify-attestation --type slsaprovenance1 "ghcr.io/marcelomatao/dispatchyard:$TAG" \
  --certificate-identity "$ID" --certificate-oidc-issuer "$ISSUER"
```

Builds are reproducible: `goreleaser build --clean` on the tag, with the Go version the
provenance records, gives binaries with the same sha256 as those in the archives. The
release workflow checks this on every release.

## License

Apache License 2.0. See [LICENSE](LICENSE). Contributions need a contributor agreement; see [CONTRIBUTING.md](CONTRIBUTING.md).

## Security

Please report security problems privately, as described in [SECURITY.md](SECURITY.md).
