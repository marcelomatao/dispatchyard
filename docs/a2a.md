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
    "level": "A",
    "kind": "pick-region",
    "repo": "acme/shop"
  }
}
```

Each field may be left out, and means what it does in the `raise_blocker` tool.
What the agent gets wrong in it is left out, with a line in the broker's log,
and the question is raised without it.

**`level` says who may answer.** At `A` a [rule](rules.md) may, and at `A` and `B`
the [judgment agent](judgment.md), if the broker has one: with no person in
between. At `C` only people and the manager agents that an admin let answer, and
at `D` only people. Ask at `C` or `D` for whatever is hard to undo.

### What the broker changes

The question is recorded, shown and signed as it stands after these steps:

1. The text parts are joined, each on a line of its own, without the spaces at
   both ends.
2. A text over the limit is cut, and ends in ` […]`: the question at 2000
   characters, an option at 200, `holds_up` at 1000, `repo` at 256. A `kind` of
   over 64 is left out. Two to ten options, no two the same, are kept; otherwise
   they are left out.
3. What looks like a secret is masked, such as `[masked:github-token]`.
4. When the agent asks the same in two tasks at once, the second question ends
   in ` (in another task: …)`, so that each gets an answer of its own.

### One question or two

A question is told by its task, its message, its words, its options, its kind and its
repository.

- Other words or options are another question, also in the same message. So is another
  kind or repository.
- The same words once more, in the same task, are the same question while it
  has no answer, and a new one once the agent had the answer. The broker tells by
  the message's `messageId`, or, without one, by the status `timestamp`: give each
  message an id of its own. Without either, the same words in one task get one
  answer, and are not raised again.
- The broker lists up to 50 questions of an agent, from at most 2 MiB of its
  replies to `ListTasks`, and a task whose id takes over 435 bytes, escaped as
  in a URL, is left out. Up to 20 of an agent's questions are open at a time, and up to 30 are
  raised in an hour. The rest wait, with a line in the broker's log.
- A question whose blocker was [removed](removing.md) is not raised again while
  the agent asks it in the same words in that task: that would write it down anew.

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

`keys` holds the broker's public key, which it serves at
`/.well-known/dispatchyard-answer-keys`; the package is `sdk/go/verify`.

The check says that the broker signed this answer to this blocker. The agent
then compares the blocker with what it asked. The `source` of the blocker's
first piece of evidence is the question's id, and the signature covers it: the
task's id, escaped as in a URL's query, a slash, and the SHA-256 of the message's
id, the question and each option, every one followed by a zero byte, in
lower-case hex. The texts are those of step 1 above, before they are cut or
masked.

```go
// messageID is that of the message that asked; without one, the status
// timestamp as the task has it, and without that too, "".
func questionID(taskID, messageID, question string, options ...string) string {
	h := sha256.New()
	for _, s := range append([]string{messageID, question}, options...) {
		h.Write(append([]byte(s), 0))
	}
	return url.QueryEscape(taskID) + "/" + hex.EncodeToString(h.Sum(nil))
}

if len(signed.Blocker.Evidence) == 0 || signed.Blocker.Evidence[0].Source != questionID(task, message, question, options...) {
	return errors.New("the answer is for another question")
}
```

The question "Which region?" of message `m-1` in the task `task-1`, with the
options `eu` and `us`, is
`task-1/b37613a8e6b2633148d4996a1d41ef9db4dface57ff2ba0ed02c5f385dd8b03e`.
An agent that asks the same words in a second message while it waits may get the
answer under the id of the first.

An agent that cannot be reached gets its answer once it can. If it was away
until the answer ran out, the question is asked again. An answer whose task
still waits a minute later is sent again, then after two minutes, four and so
on. The message has the same id every time it is sent, so an agent that got it
twice can tell.

## Another protocol

A plugin of kind `agent_protocol` can do the same for agents that speak
something else: see [Write a plugin](plugin-kit.md).
