# Start on your own computer

One command sets up a broker for you and runs it. Your agents then ask it for room before heavy
steps, and bring you the questions only you can answer. It works on Linux and macOS, needs no
account and no server, and keeps everything in one folder of yours.

## Install

There is no release yet. Once there is one:

- **Debian, Ubuntu:** `sudo dpkg -i dispatchyard_VERSION_linux_amd64.deb`
- **Fedora, RHEL, openSUSE:** `sudo rpm -i dispatchyard_VERSION_linux_amd64.rpm`
- **Arch Linux:** `sudo pacman -U dispatchyard_VERSION_linux_amd64.pkg.tar.zst`
- **Any Linux or macOS:** unpack the archive for your system and put `dispatchyard` on your PATH.

The files are on the release page, and the README says how to check them. Until then, build it with Go:

```
go install github.com/marcelomatao/dispatchyard/cmd/dispatchyard@latest
```

## Start it

```
dispatchyard up
```

The first start makes `~/.dispatchyard`, with the broker's log, its keys and `settings.json`, and says
how to connect an agent. Stop it with Ctrl-C, or close its terminal; `nohup dispatchyard up &` keeps it running
after that. The next start goes on where it stopped.

If your log may move to a cluster one day, give your install an id of its own now, because it can't
change later: `dispatchyard up --customer ana`. [Moving to a cluster](moving.md) says why.

## Connect an agent

Any agent that speaks MCP can use the broker. Add the line that `dispatchyard up` printed to the
agent's MCP settings:

```json
{"mcpServers": {"dispatchyard": {"command": "dispatchyard", "args": ["mcp"]}}}
```

The agent then has tools to register, ask for a lease, raise a blocker and wait for its answer.

## Answer an agent

```
dispatchyard blockers list
dispatchyard blockers show ID
dispatchyard blockers answer --option NUMBER ID
```

When an answer was wrong, whoever gave it, put yours in its place. `MARK` is in the
answer that `blockers show` prints, so that you overrule the one you read:

```sh
dispatchyard blockers overrule --answer MARK --option NUMBER ID
```

These commands call the first of these brokers:

1. the one that `--socket` or `--broker` names
2. the one whose admin socket `DISPATCHYARD_SOCKET` names
3. the one in the folder that `DISPATCHYARD_HOME` names
4. the cluster's that you signed in to with `dispatchyard login`
5. the one in `~/.dispatchyard`

The commands that `dispatchyard up` prints name its socket, so they reach it wherever you signed in.

## Run a step under a lease

An agent asks for a lease with `request_lease`, and runs the step through it once it is granted:

```
dispatchyard exec --lease ID -- make test
```

The broker measures this computer's memory, disk and processor once a minute, and grants a step only when it
fits. On Linux with systemd, the step is also held at its lease's memory. On macOS, and where your systemd
doesn't answer, nothing holds it, and `dispatchyard exec` says so.

## Keep it running

On Linux, the packages bring a service for your own user:

```
systemctl --user enable --now dispatchyard
```

It stops when you sign out, unless you run `loginctl enable-linger`. It starts the broker again after a crash,
but not when a setting is wrong: `systemctl --user status dispatchyard` then says which. Correct it, and run
`systemctl --user start dispatchyard`.

## Where things are

| What | Where |
|---|---|
| The folder | `~/.dispatchyard`, or what `--home` or `DISPATCHYARD_HOME` names |
| Settings | `settings.json` in it, for [plugins](plugins.md), [Slack](slack.md), [the judgment agent](judgment.md) and a lease policy |
| The broker's own log | `broker.log` in it |
| What agents and you did | `events.db` in it, which `dispatchyard log verify --sqlite` checks |

Every program that runs as you can reach the broker as you. Run an agent that you don't trust as another
user of the computer, or [use a cluster](../deploy/helm/README.md), where each agent signs in.

To remove everything, stop the broker and delete the folder. Nobody can bring back what it held.
