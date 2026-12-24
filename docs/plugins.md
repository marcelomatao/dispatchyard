# Plugins

A plugin is a separate program that adds one kind of thing to the broker:
a vault, a runner, a notifier, a model account and so on. The broker starts
a plugin only when an admin approved it, its publisher's signature checks,
and every need it names was granted. It then hands the plugin what was
granted, and nothing else.

## What a plugin ships with

Each plugin's program comes with two files beside it:

- `PROGRAM.manifest.json`, which names the plugin, its kind and version, and
  what it needs from an admin, each need with a reason:

  ```json
  {
    "name": "slack",
    "kind": "notifier",
    "version": "1.0.0",
    "needs": [
      {"name": "channel", "kind": "setting", "why": "where blockers are posted"},
      {"name": "token", "kind": "secret", "why": "to post as the app"},
      {"name": "api", "kind": "network", "why": "Slack's API, slack.com:443"}
    ]
  }
  ```

  A kind is one of `agent_protocol`, `runner`, `model_account`, `notifier`,
  `identity`, `vault` and `policy`; a need's kind is `setting`, `secret` or
  `network`.

- `PROGRAM.sig`, the publisher's Ed25519 signature, in base64, over the
  program's SHA-256 and the manifest together. Changing either one after
  signing makes the signature fail.

## Sign a plugin

A publisher makes a key pair once, and keeps the private key off the
brokers:

```sh
dispatchyard plugins keygen --out keys/acme.key
```

It writes `acme.key`, readable by its owner only, and `acme.pub`, and prints
the publishers entry for a plugins file and the key's fingerprint. An admin
compares that fingerprint with the publisher's, by a way other than the one
the key came by, before trusting it.

To sign a build, put its manifest beside it as `PROGRAM.manifest.json` and
run:

```sh
dispatchyard plugins sign --key keys/acme.key ./dispatchyard-slack
```

It writes `PROGRAM.sig`. `--manifest` and `--out` name other files, as the
release build does. An admin checks a plugin as the broker will:

```sh
dispatchyard plugins verify --publisher-key acme.pub /usr/lib/dispatchyard/plugins/slack
```

## Approve a plugin

List the publishers you trust and the plugins you approve in a plugins
file, and name it in the settings:

```json
{
  "publishers": [
    {"name": "acme", "key": "BASE64 ED25519 PUBLIC KEY"}
  ],
  "plugins": [
    {
      "name": "slack",
      "publisher": "acme",
      "program": "/usr/lib/dispatchyard/plugins/slack",
      "grants": {
        "channel": "#blockers",
        "token": "/etc/dispatchyard/slack-token",
        "api": "slack.com:443"
      }
    }
  ]
}
```

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "plugins_dir": "/var/lib/dispatchyard/plugins"
}
```

A secret's grant is the path of a file that holds it, readable by its owner
only. A plugin must be signed by the publisher its entry names. When it
needs something its entry does not grant, it does not start: grant it, or
leave the plugin out. A grant its manifest does not name is not passed on.

At start, the broker checks every plugin in the file this way, without
starting any, and refuses to start, naming the plugin, if one would fail.

## How a plugin runs

The broker copies the program it checked into a directory of its own under
`plugins_dir`, which only the broker's user can enter, and runs that copy
with an empty environment but for `DISPATCHYARD_PLUGIN_SOCKET`, the path of a
unix socket in that directory. The plugin serves gRPC there: the health
service, the `Plugin` service of `api/dispatchyard/plugin/v1`, and the
service of its kind. The broker checks that the process on the socket is
the one it started, that the plugin describes itself as its manifest does,
and then hands it its grants. What the plugin writes to its standard error
goes to the broker's log, masked, a line at a time: each line cut at
64 KiB, and at most 600 lines a minute. The broker logs how many lines it
dropped past that.

To stop a plugin, the broker sends SIGTERM, and kills it after five seconds
if it has not ended. `plugins_dir` must allow running programs; without it,
the system's directory for temporary files is used. Plugins run on Linux
only, for now.

A network need is recorded and granted like any other, but nothing yet
stops a plugin from reaching other addresses: run plugins whose publishers
you trust.

## The contract tests

Every plugin of a kind must pass its kind's contract tests, in
`internal/plugins/contract`: `Vault`, `Notifier` and `Runner`. Each starts
from a plugin the host has started and configured, and checks the promises
its kind's protocol makes, such as the codes it refuses with, that a
runner's stream ends with how its step ended, and that a stopped step ends
by a signal. A plugin's integration tests call the suite of its kind, and a
plugin written elsewhere can do the same.
