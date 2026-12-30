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
      {"name": "api", "kind": "setting", "why": "Slack's Web API, https://slack.com/api"},
      {"name": "server", "kind": "network", "why": "the host and port of Slack's Web API, slack.com:443"}
    ]
  }
  ```

  A kind is one of `agent_protocol`, `runner`, `model_account`, `notifier`,
  `identity`, `vault` and `policy`; a need's kind is `setting`, `secret` or
  `network`. A need with `"optional": true` has a default, which its reason
  names, and the plugin starts without a grant for it: the need is absent from
  what it is handed.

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

## The plugins in a release

Each release has, beside the `dispatchyard` archives, one archive of the eight
plugins for each Linux platform, `dispatchyard-plugins_VERSION_linux_ARCH.tar.gz`:
`dispatchyard-slack`, `dispatchyard-openbao`, `dispatchyard-model-accounts`,
`dispatchyard-ssh-runner`, `dispatchyard-kubernetes-runner`,
`dispatchyard-a2a`, `dispatchyard-cedar` and `dispatchyard-rego`, each with its manifest and its signature beside it. Like every file of the release, the archive is in `checksums.txt`,
which is signed with Sigstore, and has its own SBOM.

The plugins are signed with the project's plugin key. Its public half is
`deploy/plugins/dispatchyard.pub` in the repository, from the first release on; name
it as a publisher in the plugins file, and check each plugin with it:

```sh
dispatchyard plugins verify --publisher-key dispatchyard.pub dispatchyard-slack
```

### The release's plugin key

The release workflow signs the plugins with the private key in the
repository secret `PLUGIN_SIGNING_KEY`, and refuses to release without it or
when it does not match `deploy/plugins/dispatchyard.pub`. To set it up once:

1. On a machine you trust, run `dispatchyard plugins keygen --out dispatchyard.key`.
2. Put the contents of `dispatchyard.key` in the repository secret
   `PLUGIN_SIGNING_KEY`, and keep a copy offline. Delete it from that machine.
3. Commit `dispatchyard.pub` as `deploy/plugins/dispatchyard.pub`, and publish
   its fingerprint where admins can compare it.

A key in a repository secret can sign anything the release workflow runs,
so anyone who can change that workflow on a tag can sign a plugin. Moving
the signing to a separate signer is item B3 of the phase 2 fixes.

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
        "api": "https://slack.com/api",
        "server": "slack.com:443"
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
needs something its entry does not grant, and the need is not optional, it
does not start: grant it, or leave the plugin out. A grant its manifest does not name is not passed on.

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

## A plugin in a container of its own

A plugin the broker starts is only as far from the broker as its sandbox
keeps it, and the broker reads the plugin's secrets to hand them over. A
plugin can instead run elsewhere, in a container and as a user of its own,
and share only a unix socket with the broker. Then a taken-over broker can
still ask the plugin for what it does, but cannot read its secrets, such as
the vault's token, nor change what it was granted.

Where the plugin runs, its own plugins file approves it, with its grants, and
this command checks its signature, starts it in its sandbox and serves it:

```sh
dispatchyard plugins serve --plugins-file /etc/dispatchyard/plugin/plugins.json \
  --name slack --socket /run/dispatchyard/slack/plugin.sock
```

It serves until it is told to stop, and exits with an error when the plugin
ends, for its container to start again. The socket is open to its own user and
group only, so run it in the broker's group. It passes on every call but the
one that hands a plugin its grants.

The broker's plugins file then names the plugin and its socket, and nothing
else:

```json
{"plugins": [{"name": "slack", "socket": "/run/dispatchyard/slack/plugin.sock"}]}
```

The broker waits up to a minute for each such plugin to serve, checks that it
says it has that name, and connects again when it comes back. It checks no
signature itself: whoever can put a socket at that path is the plugin, so let
only the plugin's container write there.

The Helm chart always does this: each plugin in `plugins.approvals` gets a
container in the broker's pod, as user 65533, with its own plugins file and
the `plugins.secrets` that its grants name, and the broker's container gets
the sockets. The pod's network policy is still one for all its containers.
`plugins.runners` names the machines whose steps a runner plugin runs. The
[Kubernetes runner](kubernetes-runner.md#in-the-helm-chart) also needs a
service account, whose token only its container gets.

## The sandbox

A plugin that the broker starts runs as the broker's own user, so it is kept
in a Landlock sandbox, which needs Linux 5.13 or later with Landlock on. In
it, the plugin may:

- read, run and write files in its own directory, where its socket is;
- read the system's TLS roots, name resolution files, time zones and
  shared libraries, which hold no secret;
- read the files and directories its approval lists under `reads`, by
  absolute path, and nothing else of the broker's, such as its keys or
  other plugins' secrets;
- connect over TCP only to the ports of its network grants, each one or
  more addresses written `host:port` or as a URL and separated by commas,
  and to DNS (port 53), where the kernel's Landlock has
  network rules (Linux 6.7 or later). It cannot listen on a TCP port.
- where the kernel's Landlock has scopes (Linux 6.12 or later), neither
  signal processes outside its sandbox nor reach their abstract unix
  sockets.

The broker, or `plugins serve`, runs the plugin through its own program, as
`dispatchyard plugins sandbox`, which keeps itself to these rules and
then becomes the plugin. On a kernel without Landlock, a broker with
plugins to start refuses to start, and so does `plugins serve`. The setting `plugins_sandbox` is
`landlock` by default; `none` runs plugins unconfined, able to read every
file the broker can, and is only for a system that cannot do better.
`plugins serve` takes it as `--sandbox`.

The sandbox does not stop a plugin from connecting to the broker's own
unix sockets by their path, from reaching any host on a granted port, or
from sending UDP. Run plugins whose publishers you trust.

## The contract tests

Every plugin of a kind must pass its kind's contract tests, in
`sdk/go/plugin/contract`, which check the promises its kind's protocol makes:
such as the codes it refuses with, that a runner's stream ends with how its
step ended, and that a stopped step ends by a signal. The broker's own
plugins and those written elsewhere call the same ones:
[Write a plugin](plugin-kit.md) shows how.
