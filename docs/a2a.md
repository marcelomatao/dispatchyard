# Agents that speak A2A

An agent that speaks MCP raises its blockers itself. For one that speaks
[A2A](https://a2a-protocol.org), the Agent2Agent protocol, version 1.0, the
plugin `dispatchyard-a2a` does it: when a task of the agent waits for input,
its question becomes a blocker on the board, and once it is answered the
signed answer goes back as the task's next message. The agent needs no change
to be heard, and one part more to say who may answer.

The broker asks the agent every five seconds. It never starts work on it, and
asks only for the tasks that wait.

## Approve the plugin

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "a2a",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-a2a",
  "grants": {
    "agents": "acme/planner=https://planner.example.com/a2a acme/writer=jsonrpc+https://writer.example.com/rpc",
    "tokens": "/etc/dispatchyard/a2a-tokens",
    "servers": "planner.example.com:443,writer.example.com:443"
  }
}
```

- `agents` has each agent as `CUSTOMER/NAME=ADDRESS`, separated by spaces. The
  address is the one in the agent's card, for the HTTP+JSON binding, or for
  JSON-RPC with `jsonrpc+` before it. It is an `https` address, or an `http`
  one of this machine.
- `tokens` is a file with the bearer token of each agent that asks for one, as
  `CUSTOMER/NAME=TOKEN`, one on a line. Leave it out when none does.
- `servers` are the agents' hosts and ports: the plugin's sandbox lets it
  connect to those ports only.

Then say in the broker's settings which agents the plugin speaks for, as
`CUSTOMER/NAME=PLUGIN` pairs:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "agent_protocols": "acme/planner=a2a, acme/writer=a2a"
}
```

With the Helm chart it is `plugins.agentProtocols: {acme/planner: a2a}`. The
broker drops what a plugin says of any other agent, and of a customer it does
not serve: in cluster mode, one with no agent in the agents file.

## What a person sees

The text parts of the task's status message are the question. Without more,
only a person may answer it, at level D, in their own words. An agent that
wants options to choose from, or lets a [rule](rules.md) answer, adds a data
part with the media type `application/vnd.dispatchyard.question+json`:

```json
{
  "mediaType": "application/vnd.dispatchyard.question+json",
  "data": {
    "options": ["eu", "us"],
    "holds_up": "the rollout",
    "level": "C",
    "kind": "pick-region",
    "repo": "acme/shop"
  }
}
```

Each field may be left out, and means what it does in the `raise_blocker` tool.
What the agent gets wrong in it is left out, with a line in the broker's log,
and the question is raised without it.

A task that is canceled while its question waits leaves the blocker open on
the board; an answer to it then reaches nobody.

## What the agent gets

A message of role `ROLE_USER` in the same task, with two parts:

- the answer in words: the option chosen, or the text given;
- a data part with the media type
  `application/vnd.dispatchyard.signed-answer+json`: the answer as the broker
  signed it, with the blocker it answers.

An agent that acts on the answer checks the second part, since anybody who can
reach the agent can send it words. In Go:

```go
var signed struct {
	BlockerID string         `json:"blocker_id"`
	Blocker   verify.Blocker `json:"blocker"`
	Answer    verify.Answer  `json:"answer"`
}
if err := json.Unmarshal(part.Data, &signed); err != nil {
	return err
}
answer, err := verify.Check(signed.BlockerID, signed.Blocker, signed.Answer, time.Now(), keys)
```

`signed.Blocker.Question` is the question that the answer is for: compare it
with what the agent asked. `keys` holds the broker's public key, which it
serves at `/.well-known/dispatchyard-answer-keys`; the package is `sdk/go/verify`.

An agent that cannot be reached gets its answer once it can. If it was away
until the answer ran out, the question is asked again. The message has the same
id every time it is sent, so an agent that got it twice can tell.

## Another protocol

A plugin of kind `agent_protocol` can do the same for agents that speak
something else: see [Write a plugin](plugin-kit.md).
