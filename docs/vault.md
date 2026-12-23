# The OpenBao vault plugin

`dispatchyard-openbao` is the vault plugin for [OpenBao](https://openbao.org).
It gives the broker two things:

- **The broker's own secrets.** In cluster mode, the key the broker signs
  answers with and its database password can come from OpenBao instead of
  files and settings on the broker's machine.
- **Keys for model accounts, one per lease.** For each model account, an
  OpenBao secrets engine makes a new key on demand, with a lease of its own.
  The plugin reads a new key for a lease and wraps it at once in a
  single-use token, so only the wrap leaves the plugin. The step trades the
  wrap at OpenBao for the key, and the key is revoked when its lease ends.
  An engine whose keys never expire is refused.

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
plugin for your model provider, at a path like `openai/creds/step`.

Give the plugin a token with this policy and no other, changing the paths to
yours:

```hcl
path "openai/creds/step"          { capabilities = ["read"] }
path "secret/data/dispatchyard/*" { capabilities = ["read"] }
path "sys/wrapping/wrap"          { capabilities = ["update"] }
path "sys/leases/revoke"          { capabilities = ["update"] }
```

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
    "secrets": "secret/dispatchyard"
  }
}
```

The address is https, or http on a loopback address only, as OpenBao's
development server is. The token's file is readable by its owner only.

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
