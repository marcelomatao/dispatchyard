# Agent tokens

In cluster mode an agent reaches the broker's MCP endpoint over HTTPS. The broker
does not issue credentials to agents. Your team's own OAuth authorization server
(your identity provider) issues them, and the broker checks them. This follows the
[MCP authorization specification](https://modelcontextprotocol.io/specification/latest/basic/authorization):
the broker is an OAuth 2.1 *resource server*, and each agent is an OAuth *client*
that gets an access token with the client credentials grant and sends it on every
request.

Agents started by a person over stdio in local mode do not need any of this.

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
      "name": "antarez-builder",
      "issuer": "https://login.example.com/realms/agents",
      "client_id": "antarez-builder",
      "owner": "ada@example.com",
      "customer": "antarez"
    }
  ]
}
```

`issuer` must be one of `agent_auth_servers`. A client id is unique only at its own
issuer, so the broker knows an agent by the pair of `issuer` and `client_id`. Every
value is required. Unknown keys are refused.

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
