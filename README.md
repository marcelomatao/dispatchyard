# Dispatchyard

<!-- OpenSSF Scorecard (P0-06): .github/workflows/scorecard.yml runs weekly; its results are published only once the repository is public. Then uncomment this badge:
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/marcelomatao/dispatchyard/badge)](https://securityscorecards.dev/viewer/?uri=github.com/marcelomatao/dispatchyard)
-->

Dispatchyard is an open-source agent broker. It sits between many AI agents and the things they compete for: machines, model accounts and people's attention.

- **Leases.** An agent asks for room before a heavy step, and gets it only when a machine or model account can fit the step.
- **A blockers board.** A stuck agent raises a question; rules answer what they can, and the rest goes to the lowest level allowed to answer, with a signed answer pushed back to the agent.
- **Learning.** Step sizes, model choice and rules are learned from the broker's own event log, and a person confirms every rule.

Agents connect through the Model Context Protocol (MCP), so any runtime that speaks MCP can join. People see everything on a live board.

It runs as one Go binary: on a laptop with a single data file, or on a cluster with broker servers on Postgres and a small node agent on every machine.

## Status

Early build. The binary and its three commands (`server`, `node`, `ctl`) exist, and the foundations are being built test first. Nothing here is ready to use yet.

```bash
go build ./cmd/dispatchyard
./dispatchyard version
```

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
There is no seed data yet: nothing in the code reads stored data so far.

## Releases

Each version tag publishes archives for Linux and macOS on amd64 and arm64, an SPDX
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
