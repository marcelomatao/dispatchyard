# The OpenBao vault plugin

`dispatchyard-openbao` is the vault plugin for [OpenBao](https://openbao.org).
It gives the broker two things:

- **The broker's own secrets.** In cluster mode, the key the broker signs
  answers with and its database password can come from OpenBao instead of
  files and settings on the broker's machine.
- **An end to each model key with its lease.** For each model account, an
  OpenBao secrets engine makes a new key on demand, with a lease of its own.
  Each step signs in to OpenBao as its agent and reads its own key there, so
  the broker never has one to give away. The plugin revokes the key when its
  lease ends. A key that never expires is refused.

## Set up OpenBao

Keep the broker's secrets in a key/value store of version 2, each in a field
named `value`:

```sh
bao secrets enable -path=secret kv-v2
bao kv put secret/dispatchyard/answer_key value="$(head -c 32 /dev/urandom | base64)"
bao kv put secret/dispatchyard/postgres_password value='...'
```

`answer_key` is the 32-byte Ed25519 seed of the key that signs answers, in
base64. Every broker of the cluster reads the same one.

For each model account, set up an engine that makes its keys, such as a
plugin for your model provider, at a path like `openai/creds/step`. Give
its keys a short `max_ttl`, such as an hour: a key the broker cannot
revoke lives no longer than that, and the plugin sets no ceiling of its
own.

Give the plugin a token with this policy and no other, changing the paths to
yours:

```hcl
path "secret/data/dispatchyard/*"            { capabilities = ["read"] }
path "sys/leases/revoke/openai/creds/step/*" { capabilities = ["update"] }
```

The last line lets the plugin revoke the keys of that engine and no other
lease: give one for each model account's engine. The plugin's token cannot
make a key.

## Approve the plugin

Approve it in the plugins file (see [Plugins](plugins.md)) with these grants:

```json
{
  "name": "openbao",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-openbao",
  "grants": {
    "address": "https://bao.example.com:8200",
    "token": "/etc/dispatchyard/openbao-token",
    "accounts": "{\"openai\": \"openai/creds/step\"}",
    "secrets": "secret/dispatchyard",
    "server": "bao.example.com:8200"
  }
}
```

The address is https, or http on a loopback address only, as OpenBao's
development server is. The server is the same host and port: the plugin's
sandbox lets it connect to that port only. The token's file is readable by its owner only.

An account in `accounts` is every customer's. When more than one customer
shares the broker, name each account with its customer, so that one
customer's leases never get another's keys:

```json
"accounts": "{\"acme/openai\": \"openai-acme/creds/step\", \"globex/openai\": \"openai-globex/creds/step\"}"
```

The broker tells the plugin whose lease a key is for. A customer's own
entry wins over one with no customer, and an account that only another
customer has is refused.

The grant `keys_through_broker` is not set here, so the plugin refuses to
make a key for the broker. [Keys through the broker](#keys-through-the-broker)
says when to set it.

Then name the plugin in the broker's settings, and leave out what it
provides:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "vault_plugin": "openbao",
  "postgres_dsn": "postgres://dispatchyard_app@db.example.com:5432/dispatchyard"
}
```

With `vault_plugin` set, the broker signs answers with the vault's
`answer_key` when `answer_key_file` is not set, and takes the database
password from the vault's `postgres_password` when `postgres_dsn` holds none.
It starts the plugin before anything else and stops it when it stops.

## Keys for model calls

A model call's step signs in to OpenBao as its agent and reads its key there.
The broker is told only the key's id, which is no secret, to record it and to
revoke the key once the lease is released.

1. Let OpenBao check your agents' tokens, with the issuer that signs them:

   ```sh
   bao auth enable jwt
   bao write auth/jwt/config oidc_discovery_url=https://id.example.com
   ```

2. Give each customer's agents a role that may read their own engine and
   nothing else. `bound_audiences` is a name for OpenBao alone, never the
   broker's address. Bind the role to the agents that may use it, by
   `bound_subject` or `bound_claims`:

   ```sh
   echo 'path "openai-acme/creds/step" { capabilities = ["read"] }' | bao policy write acme-step -
   bao write auth/jwt/role/acme-step role_type=jwt user_claim=sub \
     bound_audiences=openbao bound_subject=acme-build-bot \
     token_policies=acme-step token_ttl=1h token_max_ttl=1h
   ```

   A key ends with the sign-in it was made under, so `token_ttl` is the
   longest a step's key works.
3. Run the step with a token whose audience is OpenBao's:

   ```sh
   dispatchyard exec --lease "$LEASE_ID" \
     --broker https://dispatchyard.example.com --token-file /run/agent/token \
     --vault https://bao.example.com:8200 --vault-key openai-acme/creds/step \
     --vault-token-file /run/agent/vault-token --vault-role acme-step \
     --key-env OPENAI_API_KEY=api_key -- python eval.py
   ```

The command gets the key in its environment: each of the key's text fields
as `DISPATCHYARD_KEY_` and the field's name in capitals, or under the names
`--key-env NAME=FIELD` gives. If the key cannot be had, the command does not
run. `--key-env` takes no name that decides what the command runs, such as
`PATH` or `LD_PRELOAD`, and the command gets no other key's
`DISPATCHYARD_KEY_` variables. The model never sees the key: it is not in any
MCP tool's result.

`exec` gets the key first and then starts the lease. If the lease does not
start, it gives up its sign-in, which revokes the key, and the command does
not run. It refuses a vault token that is also the broker's, since a broker
that was taken over could sign in with it.

OpenBao does not know about leases: an agent that signs in without `exec` can
make keys with no lease. Compare its audit log with the broker's log, which
records each lease's key id, to find such keys.

The broker records the key's id at OpenBao, never the key, and revokes the
key once the lease is released, whether by its agent, by its owner or because
its grant lapsed. A key OpenBao does not revoke is tried again, waiting longer
each time, up to an hour; the broker's log names it.

## Keys through the broker

A broker can instead ask the plugin for each step's key. This suits one
person's own machine, where nothing signs the agent in to OpenBao. **The
broker can then get a key of any account the plugin has,** so whoever takes
over the broker can too. Do not use it on a cluster.

1. Grant the plugin `"keys_through_broker": "yes"`.
2. Add to the plugin's policy, for each account's engine:

   ```hcl
   path "openai/creds/step" { capabilities = ["read"] }
   path "sys/wrapping/wrap" { capabilities = ["update"] }
   ```

3. Name the address where steps reach OpenBao in the broker's settings, which
   is https, or http on a loopback address only:

   ```json
   {
     "vault_plugin": "openbao",
     "vault_address": "https://bao.example.com:8200"
   }
   ```

`exec` then asks the broker to start the lease, which only the agent that
holds it may do. The broker asks the plugin for a new key, and the plugin
reads one and wraps it at once in a single-use token, good for two minutes.
`exec` trades the wrap at `vault_address` for the key:

```sh
dispatchyard exec --lease "$LEASE_ID" --key-from-broker \
  --broker https://dispatchyard.example.com --token-file /run/agent/token \
  --key-env OPENAI_API_KEY=api_key -- python eval.py
```

From a cluster's broker, `exec` takes a key only with `--key-from-broker`. On
a local broker, give the MCP socket instead, with `--broker-socket PATH`;
that flag is then not needed. When a wrap cannot be traded, `exec` says so:
someone may have traded it first, so treat it as a sign that the broker was
tampered with.

## When a start goes wrong

A lease starts once. If its start's answer is lost on the way, release
the lease and ask for a new one.

A model call's lease is granted only once its model account has reported
the room it has left. Of the accounts that [the model accounts
plugin](model-accounts.md) reports, only those with `"agents": true` in its
grant are leased, and each needs the same name in this plugin's `accounts`.
