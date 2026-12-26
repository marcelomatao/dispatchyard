# The agents' tools

*Made from the code by `go run ./scripts/docsite -reference`. Do not edit it here.*

An agent reaches the broker over MCP, the Model Context Protocol: on its own computer by running
`dispatchyard mcp`, and on a cluster at the broker's https address with a [token](../agent-tokens.md). It
finds these tools there, with the same schemas.

## register

Start a session for this agent. Call it once at start, then call heartbeat as often as the result says.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `label` | string |  | A short name for this session that people see on the board, such as the task the agent works on. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `heartbeat_seconds` | integer | yes | How often to call heartbeat, in seconds. |
| `session_id` | string | yes | The session's id, for heartbeat and raise_blocker. |
| `stale_at` | string | yes | When the session is marked stale unless a heartbeat comes first. |

## heartbeat

Keep this agent's session alive. A session without heartbeats is marked stale and shown so on the board.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `doing` | string |  | What the agent is doing now, in a few words, shown on the board. |
| `session_id` | string | yes | The session's id, from register. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `session_id` | string | yes | The session's id. |
| `stale_at` | string | yes | When the session is marked stale unless another heartbeat comes first. |

## raise_blocker

Raise a blocker: a question the agent cannot answer itself, with what it holds up, the evidence and when it was seen, the level that may answer (A to D) and a deadline.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `deadline` | string |  | When an answer stops being useful. |
| `evidence` | list of object |  | What the agent saw that the question rests on, each item with the time it was seen. |
| `evidence[].seen_at` | string | yes | When the agent saw it. |
| `evidence[].source` | string |  | Where it saw it, such as a file, command or page. |
| `evidence[].text` | string | yes | What it saw, as plain text. |
| `holds_up` | string | yes | What the blocker holds up until it is answered. |
| `kind` | string |  | A short name for this kind of question, the same each time it comes up, such as retry-flaky-test. A rule answers one kind in one repository, so without both the blocker never gets a rule's answer. |
| `level` | one of `A`, `B`, `C`, `D` | yes | Who may answer: A for a rule, B for the judgment model, C for a manager agent or a person, D only for a person. |
| `options` | list of string |  | The answers the agent can act on, if it has a fixed set. |
| `question` | string | yes | The question to answer, on its own. |
| `repo` | string |  | The repository the question is about, written as request_lease takes it. |
| `session_id` | string | yes | The session's id, from register. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `blocker_id` | string | yes | The blocker's id, for wait_for_answer. |

## wait_for_answer

Wait for the signed answer to a blocker this agent raised. The answer is pushed when it comes, and survives a reconnect.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `blocker_id` | string | yes | The blocker's id, from raise_blocker. |
| `output_version` | one of `v1`, `v2` |  | Which version of the output to return: v1, the default, is the output of version 1 exactly; v2 adds the blocker as the broker recorded it, which an agent needs to check the answer. |
| `timeout_seconds` | integer |  | How long to wait before returning without an answer. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `answer` | object |  | The signed answer, when state is answered. |
| `answer.answered_at` | string | yes | When they answered. |
| `answer.answered_by` | string | yes | Who answered. |
| `answer.expires_at` | string | yes | When the answer stops being valid. |
| `answer.level` | one of `A`, `B`, `C`, `D` | yes | Who may answer: A for a rule, B for the judgment model, C for a manager agent or a person, D only for a person. |
| `answer.option` | string |  | The option chosen, when the blocker had options. |
| `answer.signature` | string | yes | The broker's signature over the answer and the blocker it answers. |
| `answer.text` | string |  | The answer in words. |
| `blocker` | object |  | The blocker as the broker recorded it, with secrets masked: the content the answer's signature covers. Sent when output_version is v2, in every state. Compute its fingerprint as the answer format's specification says, compare it with fingerprint, and check the answer against it; check too that it is what the agent raised, apart from masked secrets. |
| `blocker.customer` | string | yes | The customer the blocker belongs to, as the fingerprint and the signature encode it. |
| `blocker.evidence` | list of object |  | The evidence, masked, in the order raised; left out when there was none. |
| `blocker.evidence[].seen_at` | string | yes | When the agent saw it, exact to the nanosecond: keep every digit of the fraction when computing the fingerprint. |
| `blocker.evidence[].source` | string |  | Where it saw it, masked; left out when none was given. |
| `blocker.evidence[].text` | string | yes | What it saw, masked. |
| `blocker.fingerprint` | string | yes | The blocker's fingerprint, the SHA-256 hash of its content, in lower-case hex. |
| `blocker.holds_up` | string | yes | What the blocker holds up, masked. |
| `blocker.level` | one of `A`, `B`, `C`, `D` | yes | The level the blocker was raised at. |
| `blocker.options` | list of string |  | The options, masked, in the order raised; left out when there were none. |
| `blocker.question` | string | yes | The question, masked. |
| `blocker_id` | string | yes | The blocker's id. |
| `state` | one of `pending`, `answered`, `expired` | yes | pending: no answer yet; answered: the answer is here; expired: the deadline passed with no answer. |

## answer

Answer a blocker as a manager agent, only within the level and scope an admin delegated to this agent.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `blocker_id` | string | yes | The id of the blocker to answer. |
| `option` | string |  | The option chosen, when the blocker has options. |
| `reason` | string | yes | Why this is the answer, for the record. |
| `text` | string |  | The answer in words. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `accepted` | boolean | yes | Whether the broker recorded the answer. |
| `blocker_id` | string | yes | The blocker's id. |

## subscribe

Receive the broker's events of the given kinds, within this agent's own customer.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `kinds` | list of one of `agent`, `blocker`, `answer`, `lease` | yes | The kinds of event to receive. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `subscription_id` | string | yes | The subscription's id. |

## request_lease

Ask for room on a machine or a model account for one step, before starting it. The lease may wait in the queue; call release when the step ends.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `can_wait` | boolean |  | For a model_call: its owner marked the step as able to wait. The broker may then hold it back, for up to a day, for quota that would otherwise go unused. A step without this never waits for that. |
| `command` | string | yes | The step's command, shown on the board; secrets in it are masked. |
| `estimate` | object |  | The agent's own estimate of what the step needs. The broker never sets a cap from it alone. |
| `estimate.cpu_millis` | integer |  | Processor, in thousandths of a core. |
| `estimate.disk_bytes` | integer |  | Disk, in bytes. |
| `estimate.memory_bytes` | integer |  | Memory, in bytes. |
| `estimate.tokens` | integer |  | Model tokens. |
| `kind` | one of `build`, `test`, `render`, `model_call` | yes | The kind of step. |
| `level` | one of `A`, `B`, `C`, `D` |  | For a model_call with a task_class: the highest level of decision its task touches. The broker tries models other than the best one only for work of level A or B, and never when this is left out. |
| `output_version` | one of `v1`, `v2`, `v3` |  | Which version of the output to return: v1, the default, is the output of version 1 exactly; v2 adds the step's place in the queue; v3 adds the lease's start token too. |
| `repo` | string | yes | The repository the step runs in. |
| `session_id` | string | yes | The session's id, from register. |
| `task_class` | string |  | For a model_call: what kind of task the call is for, such as code-review. Where the broker chooses models for that class, the lease's start names the model to call. |
| `urgency` | one of `high`, `normal`, `low` |  | How soon the step needs room: queued steps get room by urgency, then by age. Normal when left out. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `lease_id` | string | yes | The lease's id, from request_lease. |
| `place` | integer |  | The step's place in the queue, counted from 1, while it is queued; left out otherwise. The board shows the same place. |
| `reason` | string |  | Why the lease waits, was taken back or was released; may be empty. |
| `start_token` | string |  | The lease's start token, given only to output version v3. Keep it secret: put it in DISPATCHYARD_START_TOKEN for dispatchyard exec, which shows it to the node agent. The broker keeps only its hash and never gives it again. |
| `state` | one of `requested`, `queued`, `granted`, `running`, `released`, `taken_back` | yes | Where the lease is: requested, queued, granted, running, released or taken_back. |

## release

Hand back a lease's room when its step ends, with what it used if known, or give up a lease that has not started.

**What it takes**

| Field | Type | Required | What it is |
|---|---|---|---|
| `change` | object |  | The size of the change the step made, from the commits made under the lease: the agent's own claim, which the broker records as it is. A count the agent could not read is left out, and stays unknown. |
| `change.commits` | integer |  | How many commits were made under the lease. |
| `change.files` | integer |  | Files those commits touched. |
| `change.lines_added` | integer |  | Lines added by those commits. |
| `change.lines_removed` | integer |  | Lines removed by those commits. |
| `lease_id` | string | yes | The lease's id, from request_lease. |
| `outcome` | one of `succeeded`, `failed` |  | How the step went, as its agent saw it: whether it did what it was for. For a model call, whether its result passed the task's tests and review; when that is known only later, release the lease without it and call release again with it, once. |
| `used` | object |  | What the step used, if the agent knows it. |
| `used.cpu_millis` | integer |  | Processor, in thousandths of a core. |
| `used.disk_bytes` | integer |  | Disk, in bytes. |
| `used.memory_bytes` | integer |  | Memory, in bytes. |
| `used.tokens` | integer |  | Model tokens. |

**What it gives back**

| Field | Type | Required | What it is |
|---|---|---|---|
| `change` | object |  | The size of the change the step made, from the commits made under the lease: the agent's own claim, which the broker records as it is. A count the agent could not read is left out, and stays unknown. |
| `change.commits` | integer |  | How many commits were made under the lease. |
| `change.files` | integer |  | Files those commits touched. |
| `change.lines_added` | integer |  | Lines added by those commits. |
| `change.lines_removed` | integer |  | Lines removed by those commits. |
| `lease_id` | string | yes | The lease's id, from request_lease. |
| `outcome` | one of `succeeded`, `failed` |  | The outcome recorded with the lease, given back only to a caller that sent one. |
| `reason` | string |  | Why the lease waits, was taken back or was released; may be empty. |
| `review` | one of `person` |  | Set to person when the change is far larger than usual for its class of task: have a person review it. Given back only to a caller that sent an outcome. |
| `state` | one of `requested`, `queued`, `granted`, `running`, `released`, `taken_back` | yes | Where the lease is: requested, queued, granted, running, released or taken_back. |
