# What this package implements, and where it is tested

Built against the **MCP authorization specification, revision 2026-07-28**
(the revision `modelcontextprotocol.io/specification/latest` served on
2026-12-18), its pages *Authorization Server Discovery* and *Security
Considerations*, and the RFCs they point to for a resource server:
RFC 9728 (Protected Resource Metadata), RFC 8707 (Resource Indicators),
RFC 6750 (Bearer Token Usage) and OAuth 2.1 (draft-ietf-oauth-v2-1-13)
section 5. The draft revision was not used. Re-read these when the
specification gets a new dated revision.

The broker is the *MCP server*, that is the OAuth *resource server*. The
requirements on clients and authorization servers are theirs; this list
holds the ones on the server, and the tests that cover each. `I:` marks an
integration test (`-tags=integration`), the rest are unit tests.

## Requirements (MUST)

| # | Requirement (source) | Where | Tests |
| --- | --- | --- | --- |
| 1 | MCP servers MUST implement OAuth 2.0 Protected Resource Metadata (MCP Overview 4; Discovery) | `metadata.go` | TestMetadataServesTheDocument, I: TestIntegrationAgentFollowsTheChallenge |
| 2 | The metadata MUST include `authorization_servers` with at least one server (Discovery) | `NewMetadata` | TestNewMetadataRefuses ("no authorization server"), TestMetadataServesTheDocument |
| 3 | MUST implement a discovery mechanism: `resource_metadata` in `WWW-Authenticate` on 401 (RFC 9728 5.1), and the well-known URI with the suffix inserted between host and path, trailing slash after the host removed (RFC 9728 3) — both are done | `Metadata.Path/URL`, `Guard.challenge` | TestMetadataPath, TestGuardChallengesWithoutAToken, I: TestIntegrationAgentFollowsTheChallenge |
| 4 | Metadata is queried with GET and answered 200 with `application/json` (RFC 9728 3.1, 3.2); its `resource` MUST be identical to the resource identifier (RFC 9728 3.3) | `Metadata.ServeHTTP` | TestMetadataServesTheDocument, TestMetadataRefusesOtherMethods, I: TestIntegrationAgentFollowsTheChallenge |
| 5 | Parameters with zero values MUST be omitted (RFC 9728 3.2) | `NewMetadata` refuses empty lists | TestNewMetadataRefuses |
| 6 | The resource identifier has no fragment (RFC 8707 2); canonical form: lower-case scheme and host, no trailing slash (MCP, Canonical Server URI) | `parseResource`, config `checkResource` | TestNewMetadataRefuses, config TestValidateRefusesAgentSettings |
| 7 | Tokens MUST come in the Authorization header and MUST NOT be accepted from the query string (MCP Token Requirements; OAuth 2.1 5.1) | `bearer` reads only the header | TestGuardChallengesWithoutAToken ("token only in the query"), I: TestIntegrationRefusals ("token in the query string is ignored") |
| 8 | MUST validate access tokens as OAuth 2.1 5.2 says, before processing the request (Token Handling; Access Token Privilege Restriction): signature, issuer, expiry | `verifier.verify`, `verifier.check` | TestVerifyRefuses, I: TestIntegrationRefusals ("expired token", "wrong issuer", "unknown signing key", "trusted issuer named, signed by another key", "alg none", "HMAC keyed with the public key", "oversize token") |
| 9 | MUST validate that tokens were issued specifically for this server as audience (RFC 8707 2); MUST reject tokens that do not include it in the audience claim; MUST only accept tokens valid for its own resources | `verifier.forThisResource` | TestVerifyRefuses ("wrong audience", "no audience", "audience is the client id", "audience with a trailing slash"), I: TestIntegrationRefusals ("wrong audience", "token issued for another service") |
| 10 | Invalid or expired tokens MUST receive a 401 (Token Handling; OAuth 2.1 5.3) with `error="invalid_token"` (RFC 6750 3.1) | `Guard.Wrap` | TestGuardRefusesABadToken, I: TestIntegrationRefusals |
| 11 | MUST return 401 when authorization is required, 403 for invalid scopes or insufficient permissions, 400 for a malformed authorization request (Error Handling) | `Guard.Wrap`, `bearer` | TestGuardChallengesWithoutAToken, TestGuardRefusesTooFewScopes, TestGuardRefusesAnUnregisteredClient, TestGuardRefusesAMalformedRequest, I: TestIntegrationRefusals |
| 12 | MUST NOT accept or transit any other tokens; MUST NOT pass through the token it received (Token Handling; Access Token Privilege Restriction; token passthrough) | `Identity` has no token; `Wrap` deletes the Authorization header before calling the next handler; the package makes no outbound request with a token | TestGuardLetsARegisteredAgentIn (header gone), I: TestIntegrationAgentFollowsTheChallenge (handler checks the header is gone) |
| 13 | MUST implement secure token storage (Token Theft; OAuth 2.1 7.1): tokens are not cached or logged on the server | tokens are never stored or logged; errors hold no part of a token | TestGuardNeverLogsTheToken, TestVerifyErrorsDoNotHoldTheToken |
| 14 | MUST account for scope hierarchies | the broker defines one scope, `dispatchyard:agent`, so there is no hierarchy to account for | — |
| 15 | Communication security: authorization server endpoints MUST be https (Communication Security) | every fetch is https only, redirects too | TestDiscoverRefusesBadMetadata ("http jwks_uri"), TestDiscoverFollowsNoRedirectToHTTP, config TestValidateRefusesAgentSettings ("http authorization server") |
| 16 | An authorization server metadata document whose `issuer` differs from the one the URL was built from MUST NOT be used (Discovery; RFC 8414 3.3) — a client rule, applied here when the broker reads the server's metadata to find its keys | `discover` | TestDiscoverRefusesBadMetadata ("another issuer", "issuer with a trailing slash") |

## SHOULDs followed

- `scope` in the 401 challenge, and `error="insufficient_scope"`, `scope` and
  `resource_metadata` on a 403 for too few scopes: TestGuardChallengesWithoutAToken,
  TestGuardRefusesTooFewScopes.
- No `offline_access` in `scopes_supported` or a challenge: TestNewMetadataRefuses.
- Upper-case scheme and host accepted in a token's audience: TestVerifyAcceptsAGoodToken.

## Beyond the specification

These are choices of this package, not requirements of the specification:
only asymmetric signature algorithms; a `kid` in every token; a `typ` of
`at+jwt` or `JWT` if one is present; `exp` required; 30 seconds of clock
skew; tokens at most 16 KiB; key sets and metadata at most 256 KiB, fetched
with a 10 second timeout and at most three https redirects, refetched for an
unknown key id at most every 30 seconds and at least every hour; and an
agent identified by the pair of issuer and client id, read from `client_id`,
else `azp`, else `sub`.
