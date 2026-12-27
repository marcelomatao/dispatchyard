# The model accounts plugin

`dispatchyard-model-accounts` lets the broker call models with accounts at
[Anthropic](https://platform.claude.com/docs), [OpenAI](https://developers.openai.com)
and [OpenRouter](https://openrouter.ai/docs), and tells it how much of each
account's quotas is left. The plugin gets each account's key from
[OpenBao](https://openbao.org) itself, so the broker never holds one, and it
calls only the models you list for an account.

This is for the broker's own calls. Agents' steps get their keys from OpenBao
on their own; see [The OpenBao vault plugin](vault.md). An account may be for
both: see [Accounts that agents use too](#accounts-that-agents-use-too).

## Set up OpenBao

An account's key can come from an engine that makes keys on demand, or from a
key/value store of version 2:

```sh
bao kv put secret/models/anthropic value='...'
```

The plugin ends a key that an engine made once a newer one took its place, or
its provider refused it, and the last call with it is over. A call may take a
minute and 15 ms for each token it may write, and uses a key only if it holds
half a minute longer than that. So give an engine's keys a lifetime of an hour
or so: one of a few minutes makes a new key for each call. The plugin reads a
stored key again every five minutes, and at once when the provider refuses it,
so you can change it there at any time.

Give the plugin a token with a policy for its accounts' keys and nothing
else, changing the paths to yours:

```hcl
path "secret/data/models/anthropic"            { capabilities = ["read"] }
path "openai/creds/broker"                     { capabilities = ["read"] }
path "sys/leases/revoke/openai/creds/broker/*" { capabilities = ["update"] }
```

Set a spending limit on each key at its provider too: the plugin limits which
models are called, not how often.

## Approve the plugin

Approve it in the plugins file (see [Plugins](plugins.md)) with these grants,
and name it in the settings:

```json
{
  "name": "model-accounts",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-model-accounts",
  "grants": {
    "accounts": "{\"claude\": {\"provider\": \"anthropic\", \"key\": \"secret/data/models/anthropic\", \"models\": [\"claude-haiku-5-5\"]}}",
    "vault": "https://bao.example.com:8200",
    "token": "/etc/dispatchyard/models-token",
    "servers": "bao.example.com:8200,api.anthropic.com:443"
  }
}
```

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "model_accounts_plugin": "model-accounts"
}
```

In the Helm chart, name it in `plugins.modelAccounts`.

`accounts` is a JSON object of each account's name to:

| Field      | Meaning                                                                                 |
|------------|-----------------------------------------------------------------------------------------|
| `provider` | `anthropic`, `openai` or `openrouter`                                                   |
| `key`      | the path of its key at OpenBao: an engine's, or a stored one's with `/data/` in it      |
| `field`    | the field that holds the key there; `value` when left out                               |
| `models`   | the models the broker may call, as the provider names them                              |
| `agents`   | `true` when agents' steps may use the account too; see below                            |
| `address`  | used in place of the provider's own, such as a proxy's: `https`, or `http` on loopback   |

An account named `acme/claude` is customer `acme`'s alone, and is used in place
of one named `claude` for that customer.

`servers` lists the host and port of OpenBao and of each provider you use:
`api.anthropic.com:443`, `api.openai.com:443` or `openrouter.ai:443`.

## Accounts that agents use too

The broker leases agents' model calls on the accounts it knows the quotas of,
and leaves out those of this plugin unless their entry has `"agents": true`.
Set that only for an account that agents can get a key for, and give it the
same name here as in the vault plugin's `accounts` grant, customer included.
The account's quotas should be the same ones too: keys of the same
organization at its provider, for example.

## What providers are sent

A call has the instructions and the input the broker gives, and the JSON
Schema of the answer. The model gets no tools. OpenAI is told to store
nothing, and OpenRouter to use only endpoints that it lists as having zero data
retention, at providers that don't train on what they are sent, so a model with
none of these cannot be called. OpenRouter also uses endpoints that keep a call to look for
abuse (Safety Retention), unless your privacy settings there leave them out,
which only you can set. What Anthropic keeps is set by your agreement with it.

## Quotas

Each minute, the leading broker records what changed in the accounts' quotas,
and the board's machines page shows them. Anthropic and OpenAI say them only
beside an answer, so their accounts appear after the first call, and show the
limits of that call's window. They set most limits for each model, so each
quota has the name of the model it is of, such as `claude-haiku-5-5 requests`.
The broker goes by an account's scarcest quota, whichever model a step calls:
while one model's is used up, no step gets the account until it resets.

For OpenRouter, the key's own spending limit shows in US cents. An account
whose provider sets it no limit shows as having none, and counts as all free
when the broker picks an account for a step.

An account that you take out of `accounts`, or give to another customer alone,
is off the board and gets no more steps once the broker has started with the new
grant. The plugin is what says so: a broker that runs without it keeps every
account as last reported. So before you stop using the plugin, start the broker
once with a grant of one account without `agents`. That one stays on the board,
and no step gets an account that nothing reports any more.
