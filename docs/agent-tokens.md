# Agent tokens

In cluster mode an agent reaches the broker's MCP endpoint over HTTPS. The broker
does not issue credentials to agents. Your team's own OAuth authorization server
(your identity provider) issues them, and the broker checks them. This follows the
[MCP authorization specification](https://modelcontextprotocol.io/specification/latest/basic/authorization):
the broker is an OAuth 2.1 *resource server*, and each agent is an OAuth *client*
that gets an access token with the client credentials grant and sends it on every
request.

Agents started by a person over stdio in local mode do not need any of this.

Any provider that meets the checks below will do. The one tested is
[Keycloak](https://www.keycloak.org/) (26.8.2): the worked example below is what the
end-to-end test `TestE2EAgentTokensFromKeycloak` sets up, and it works with the
broker's checks unchanged. Dex cannot be used for agent tokens; see
[below](#dex-cannot-be-used-for-agent-tokens).

## What the broker checks, and why

The broker accepts a request only when its `Authorization` header carries a bearer
token that passes every check below. A token anywhere else, such as in the query
string, is ignored.

| Check | Why |
| --- | --- |
| It is a JWT signed with an asymmetric algorithm (RS, PS, ES or EdDSA), with a `kid` in its header | The broker checks the signature with the provider's published public keys and never shares a secret with it. `none` and HMAC are refused, so nobody can sign a token with a public key. |
| `iss` is exactly one of `agent_auth_servers` | Only providers you named are trusted. |
| The signing key is in that provider's key set | The broker finds the key set from the provider's metadata (`/.well-known/oauth-authorization-server` or `/.well-known/openid-configuration`, over https), and the metadata's `issuer` must be the same URL. |
| `exp` is set and not past (30 seconds of clock skew), and `nbf`, if set, has passed | A token works for a limited time only. The broker cannot revoke a token, so keep tokens short-lived. |
| `aud` holds `mcp_resource` exactly (scheme and host in any case) | A token issued for another service cannot be replayed at the broker, and a broker's token cannot be replayed elsewhere (RFC 8707, required by MCP). |
| `scope` (a space-separated string) or `scp` (a string or a list) holds `dispatchyard:agent` | The client was granted access to the broker, not just a token for some other purpose. |
| `client_id`, else `azp`, else `sub` names a client, and `client_id` and `azp` do not differ | The broker maps this client to a registered agent. |
| That client, at that issuer, is in `agents_file` | Only agents you registered get in, each with an owner and a customer. |
| A `typ` header, if present, is `at+jwt` or `JWT` | An ID token or another kind of JWT with a different type is not taken as an access token. |
| The token is at most 16 KiB | Bounds the work done on untrusted input. |

The broker never logs, stores or passes on a token. What reaches the broker's own
code is the agent's name, owner and customer, and the token's issuer, client, scopes
and expiry.

## Set it up

### 1. Pick the broker's resource URL

The resource URL is the https URL agents call the MCP endpoint at, in canonical form:
lower-case scheme and host, no trailing slash, no query or fragment. For example
`https://dispatchyard.example.com/mcp`. Tokens must name this exact string in `aud`.

### 2. Register the broker at your provider

Most providers call this an API or a resource server. Give it:

- an identifier (audience) equal to the resource URL;
- a scope named `dispatchyard:agent`.

### 3. Register each agent as a client

For each agent, make a confidential client that:

- may use the `client_credentials` grant;
- is granted the `dispatchyard:agent` scope for the broker's API;
- gets tokens whose `aud` is the resource URL.

Keep the token lifetime short, minutes rather than days. The agent keeps its client
secret, or private key, to itself; the broker never sees it.

The agent asks for a token at the provider's token endpoint:

```
POST /token
Content-Type: application/x-www-form-urlencoded
Authorization: Basic <client id and secret>

grant_type=client_credentials&scope=dispatchyard:agent&resource=https://dispatchyard.example.com/mcp
```

`resource` is the RFC 8707 resource indicator. Providers differ in how a client
names the audience it wants: some read `resource`, some an `audience` parameter,
and some set it on the client or the API. Use what yours documents.

Then it calls the broker with `Authorization: Bearer <access token>`.

### 4. Configure the broker

In the settings file (or as `DISPATCHYARD_<NAME>` environment variables):

```json
{
  "mcp_resource": "https://dispatchyard.example.com/mcp",
  "agent_auth_servers": "https://login.example.com/realms/agents",
  "agents_file": "/etc/dispatchyard/agents.json"
}
```

- `mcp_resource` is the resource URL from step 1.
- `agent_auth_servers` lists the issuer URLs of the providers you trust, separated
  by spaces. Each must be https and match the `iss` of its tokens exactly.
- `agents_file` is the registry of agents. Set all three of these settings, or none.

The agents file lists every agent:

```json
{
  "agents": [
    {
      "name": "build-bot",
      "issuer": "https://login.example.com/realms/agents",
      "client_id": "build-bot",
      "owner": "ada@example.com",
      "customer": "acme"
    }
  ]
}
```

`issuer` must be one of `agent_auth_servers`. A client id is unique only at its own
issuer, so the broker knows an agent by the pair of `issuer` and `client_id`. Every
value is required. Unknown keys are refused.

`owner` is the person responsible for the agent, written as the board shows them
once signed in: their verified email, or else their subject. When one of the
agent's leases is asked about on the leases page, because the agent went silent,
only that person may keep or release it, or an operator who may answer blockers
of level D, standing in. An owner written any other way can only be stood in for.

## How an agent finds out what it needs

An agent that calls the broker without a token gets `401` with a challenge:

```
WWW-Authenticate: Bearer resource_metadata="https://dispatchyard.example.com/.well-known/oauth-protected-resource/mcp", scope="dispatchyard:agent"
```

That URL serves the broker's protected resource metadata (RFC 9728): the resource
URL, the authorization servers in `agent_auth_servers`, the scope
`dispatchyard:agent`, and that tokens go in the header.

## When a token is refused

| Answer | Meaning |
| --- | --- |
| `401`, no error | No bearer token in the `Authorization` header. |
| `400`, `error="invalid_request"` | The `Authorization` header is malformed, or sent twice. |
| `401`, `error="invalid_token"` | The token failed a check: signature, issuer, expiry, audience, client, type or size. The broker's log says which check, never the token. |
| `403`, not registered | The token is valid, but its client is not in `agents_file`. |
| `403`, `error="insufficient_scope"` | The token is valid and its client registered, but it lacks `dispatchyard:agent`. |

## Check your provider's tokens

Before you register agents, get one token with client credentials and decode its
payload (the middle part of the JWT, base64url). It must show:

- `iss`: one of `agent_auth_servers`, exactly;
- `aud`: the resource URL, alone or in a list;
- `scope` or `scp`: holding `dispatchyard:agent`;
- `client_id` or `azp` (or, if neither, `sub`): the client id you put in `agents_file`;
- `exp`: a short time ahead.

And its header must show an `alg` from the list above and a `kid`. A provider that
cannot put the scope or the audience in its access tokens cannot issue tokens the
broker accepts.

## Worked example: Keycloak

This is the set-up the end-to-end test imports into Keycloak
(`test/e2e/testdata/keycloak-realm.json`), with example names. The broker's resource
URL is `https://dispatchyard.example.com/mcp`, and the agents' realm is `agents` at
`https://login.example.com`, so its issuer is
`https://login.example.com/realms/agents`. Keycloak's admin console has a form for
each part; the JSON is what a realm export shows.

### The client scope

A client scope named `dispatchyard:agent`, for OpenID Connect, that Keycloak names
in the token's `scope` claim (*Include in token scope* on):

```json
{
  "name": "dispatchyard:agent",
  "protocol": "openid-connect",
  "attributes": {
    "include.in.token.scope": "true",
    "display.on.consent.screen": "false"
  }
}
```

### The client, one per agent

A confidential client with only service accounts on (the client credentials grant),
the client scope as a **default** scope, so every token it gets has it, and an
audience mapper that puts the broker's resource URL in `aud`:

```json
{
  "clientId": "build-bot",
  "enabled": true,
  "protocol": "openid-connect",
  "publicClient": false,
  "clientAuthenticatorType": "client-secret",
  "standardFlowEnabled": false,
  "directAccessGrantsEnabled": false,
  "serviceAccountsEnabled": true,
  "fullScopeAllowed": false,
  "defaultClientScopes": ["basic", "dispatchyard:agent"],
  "optionalClientScopes": [],
  "attributes": {
    "access.token.lifespan": "300",
    "access.token.header.type.rfc9068": "true"
  },
  "protocolMappers": [
    {
      "name": "the broker's resource URL",
      "protocol": "openid-connect",
      "protocolMapper": "oidc-audience-mapper",
      "config": {
        "included.custom.audience": "https://dispatchyard.example.com/mcp",
        "access.token.claim": "true",
        "id.token.claim": "false",
        "introspection.token.claim": "true"
      }
    }
  ]
}
```

- **The audience mapper** is the part most often missed. In the console it is a
  mapper of type *Audience* on the client's dedicated scope, with *Included Custom
  Audience* set to the resource URL and *Add to access token* on. Without it the
  token's `aud` does not name the broker, and every call gets `401`. The agent's
  token request needs no `resource` or `audience` parameter: the mapper sets `aud`.
- **The scope as a default scope** means the agent gets it whether or not it asks.
  An agent may also ask for it with `scope=dispatchyard:agent`, as the broker's
  challenge says. As an optional scope, the agent would have to ask every time.
- `access.token.lifespan` is in seconds (*Access Token Lifespan* under the client's
  advanced settings). Keep it short: the broker cannot revoke a token.
- `access.token.header.type.rfc9068` makes the header's `typ` `at+jwt` (RFC 9068)
  instead of `JWT`. The broker takes either; `at+jwt` stops any other kind of JWT
  from being mistaken for an access token by other services too.
- `fullScopeAllowed: false` and only the `basic` and `dispatchyard:agent` default
  scopes keep the token small: no realm roles and no profile claims.
  Keycloak adds its `service_account` scope by itself when service accounts are on,
  which puts the `client_id` claim in the token.

The client secret stays with the agent. Keycloak can also authenticate the client
with a signed JWT instead of a secret (*Signed JWT* as the client authenticator),
which keeps no shared secret at all.

### The broker's settings and agents file

```json
{
  "mcp_resource": "https://dispatchyard.example.com/mcp",
  "agent_auth_servers": "https://login.example.com/realms/agents",
  "agents_file": "/etc/dispatchyard/agents.json"
}
```

```json
{
  "agents": [
    {
      "name": "build-bot",
      "issuer": "https://login.example.com/realms/agents",
      "client_id": "build-bot",
      "owner": "ada@example.com",
      "customer": "acme"
    }
  ]
}
```

`agent_auth_servers` is the realm's issuer: the realm URL, with no trailing slash and
nothing after the realm's name. The broker finds Keycloak's keys from
`https://login.example.com/realms/agents/.well-known/openid-configuration`, which
it tries after the RFC 8414 locations.

### Getting a token

The token endpoint is in the realm's metadata, as `token_endpoint`:

```bash
curl --fail --silent \
  --user "build-bot:$CLIENT_SECRET" \
  --data grant_type=client_credentials \
  --data scope=dispatchyard:agent \
  https://login.example.com/realms/agents/protocol/openid-connect/token
```

The answer's `access_token` goes in `Authorization: Bearer <access token>` on every
call to `https://dispatchyard.example.com/mcp`. Decoded, Keycloak's token shows what
the broker checks:

- header: `alg` `RS256`, `kid`, `typ` `at+jwt`;
- `iss`: `https://login.example.com/realms/agents`;
- `aud`: `https://dispatchyard.example.com/mcp`;
- `scope`: `dispatchyard:agent`, with any other scopes the client has;
- `azp` and `client_id`: `build-bot`;
- `exp`: `access.token.lifespan` seconds ahead.

It also carries `typ: Bearer` in its claims. That is Keycloak's own claim, not the
JWT header the broker checks, and the broker ignores it.

What the test proves with this set-up: the agent gets in; a client without the
scope gets `403` with `error="insufficient_scope"`; a client whose audience is
another service gets `401`; a client the broker does not know gets `403`; and a
token past its lifetime (and the 30 seconds of skew) gets `401`.

## Dex cannot be used for agent tokens

Dex works for people's sign-in, and the broker's sign-in tests use it. It cannot
issue tokens the broker accepts from agents: with the client credentials grant it
refuses the scope `dispatchyard:agent` with `invalid_scope`, and it writes no
`scope` or `scp` claim in the tokens it does issue. Every Dex token would get
`403 insufficient_scope`. The broker does not relax the scope check for such
providers: without it, any client of the provider with the right audience would be
an agent.

## Other providers

Whatever the provider, the broker needs the same from it. Check a new provider,
such as a team's own identity service, against this list before you register
agents:

1. **Client credentials** for confidential clients, one client per agent.
2. **A JWT access token**, signed with RS, PS, ES or EdDSA, with a `kid` header,
   and a `typ` header of `at+jwt` or `JWT` if it has one. Opaque tokens, which need
   introspection, are not accepted.
3. **Metadata over https** at `/.well-known/oauth-authorization-server` or
   `/.well-known/openid-configuration` (inserted after the host, or appended to the
   issuer's path), whose `issuer` is exactly the tokens' `iss` and whose `jwks_uri`
   is https.
4. **The audience**: `aud` holds the broker's resource URL exactly, from a
   `resource` parameter, an `audience` parameter or the client's settings.
5. **The scope**: `dispatchyard:agent` in a `scope` claim (a space-separated
   string) or an `scp` claim (a string or a list). This is the requirement Dex fails.
6. **The client**: `client_id`, else `azp`, else `sub` names the client, and
   `client_id` and `azp` agree when both are there.
7. **`exp`**, short, and `nbf` if any, against a clock within 30 seconds of the
   broker's.
8. **At most 16 KiB** per token.

A provider that meets all eight works with the broker's settings and agents file
alone, as Keycloak does. "Check your provider's tokens" above says how to look at a
token.
