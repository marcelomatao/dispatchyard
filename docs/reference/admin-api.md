# The admin API

*Made from the code by `go run ./scripts/docsite -reference`. Do not edit it here.*

The board's and the command line's own view of the broker, for tools of yours. It is gRPC, defined in
[admin.proto](../../api/dispatchyard/admin/v1/admin.proto), and the same as JSON under `/v1/` on the
broker's https address. The [OpenAPI file](../../api/dispatchyard/admin/v1/admin.swagger.json) is
what this page is made from.

- **Cluster mode:** send the ID token of a person's sign-in as `Authorization: Bearer TOKEN`. What the
  person may do is what the [roles file](../cluster.md#roles) gives their groups. Health needs no sign-in.
- **Local mode:** the whole API is on the broker's socket, for the user who runs it. The loopback port answers
  health alone.

An error is a JSON object with `code`, a gRPC status code, and `message`.

## GET /v1/customers

ListCustomers lists the customers the settings name, then those
created, in the order they were created: those the caller may read.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `pageSize` | query | integer |  | The most customers to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListCustomersResponse](#listcustomersresponse).

## POST /v1/customers

CreateCustomer creates a customer, with its own key and its own log.
Admins only. A customer the broker's settings name exists already.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `body` | body | [CreateCustomerRequest](#createcustomerrequest) | yes | CreateCustomerRequest asks for a new customer. |

Gives back [Customer](#customer).

## GET /v1/customers/{customerId}/agents

ListAgents lists a customer's agents that have registered a session,
by name, with how many of their sessions are live and stale.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `pageSize` | query | integer |  | The most agents to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListAgentsResponse](#listagentsresponse).

## GET /v1/customers/{customerId}/answers

ListAnswers lists the answers recorded for a customer's blockers, in
the order they were given.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `pageSize` | query | integer |  | The most answers to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListAnswersResponse](#listanswersresponse).

## GET /v1/customers/{customerId}/blockers

ListBlockers lists a customer's blockers by their clear fields, the
soonest deadline first, those without one after, then in the order
they were raised. Their sealed content is not opened: GetBlocker opens
it.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `levels` | query | list of one of `LEVEL_UNSPECIFIED`, `LEVEL_A`, `LEVEL_B`, `LEVEL_C`, `LEVEL_D` |  | Only blockers at these levels, when any are given. - LEVEL_A: a rule - LEVEL_B: the judgment model - LEVEL_C: a manager agent or a person - LEVEL_D: only a person |
| `states` | query | list of one of `BLOCKER_STATE_UNSPECIFIED`, `BLOCKER_STATE_OPEN`, `BLOCKER_STATE_ANSWERED`, `BLOCKER_STATE_PAST_DEADLINE` |  | Only blockers in these states, when any are given. - BLOCKER_STATE_OPEN: Not answered, and its deadline, if any, has not come. - BLOCKER_STATE_PAST_DEADLINE: Not answered, and its deadline has come: it can no longer be answered. |
| `deadlineBefore` | query | string |  | Only blockers whose deadline is before this time, when set. |
| `pageSize` | query | integer |  | The most blockers to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListBlockersResponse](#listblockersresponse).

## GET /v1/customers/{customerId}/blockers/{blockerId}

GetBlocker returns one blocker with its sealed content opened, as the
agent's mask left it, and its answer when it has one.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `blockerId` | path | string | yes |  |

Gives back [Blocker](#blocker).

## POST /v1/customers/{customerId}/blockers/{blockerId}:answer

AnswerBlocker answers a blocker as the calling person, and returns the
signed answer, which the waiting agent then receives. Only an operator
who is not an admin may answer, up to the highest level they were
given. The caller's sign-in time must be known (an ID token without
auth_time is not enough: ask the provider for it with max_age), and
for levels C and D it must be recent: within ten minutes unless the
broker is set otherwise. A sign-in too old is refused as
UNAUTHENTICATED: sign in again.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `blockerId` | path | string | yes |  |
| `body` | body | [AnswerBlockerBody](#answerblockerbody) | yes |  |

Gives back [Answer](#answer).

## GET /v1/customers/{customerId}/delegations

ListDelegations lists a customer's delegations, revoked and expired
ones too, in the order they were granted. Admins only.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `pageSize` | query | integer |  | The most delegations to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListDelegationsResponse](#listdelegationsresponse).

## POST /v1/customers/{customerId}/delegations

CreateDelegation lets a customer's registered manager agent answer the
blockers of some of the customer's registered agents, up to a level a
manager agent may answer, until a time at most 90 days away. Admins
only.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `body` | body | [CreateDelegationBody](#createdelegationbody) | yes |  |

Gives back [Delegation](#delegation).

## POST /v1/customers/{customerId}/delegations/{delegationId}:revoke

RevokeDelegation ends a delegation now; revoking it again changes
nothing. Admins only.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `delegationId` | path | string | yes |  |
| `body` | body | [RevokeDelegationBody](#revokedelegationbody) | yes |  |

Gives back [Delegation](#delegation).

## GET /v1/customers/{customerId}/sessions

ListSessions lists a customer's agent sessions, stale ones included,
by agent name, then by when they registered.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `agent` | query | string |  | Only this agent's sessions, when set. |
| `pageSize` | query | integer |  | The most sessions to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListSessionsResponse](#listsessionsresponse).

## GET /v1/health

Health reports whether this broker is serving calls.

Gives back [HealthResponse](#healthresponse).

## GET /v1/version

Version reports the version of the running binary.

Gives back [VersionResponse](#versionresponse).

## The objects

### AnswerBlockerBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `option` | string |  | One of the blocker's options, or empty; text is required when no option is chosen and the blocker offers none. |
| `reason` | string |  | Why, kept sealed with the answer; it is not signed. |
| `text` | string |  |  |
| `ttl` | string |  | How long the answer holds: a day when not set, a week at most. |

### CreateDelegationBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `agent` | string |  | The manager agent: a registered agent of the customer. |
| `agents` | list of string |  | The registered agents of the customer whose blockers it may answer, 1 to 64 of them, never the manager agent itself. |
| `expireTime` | string |  | When the delegation ends; required. |
| `maxLevel` | [Level](#level) |  | The highest level it may answer: A, B or C. |

### RevokeDelegationBody

Nothing.

### googleRpcStatus

| Field | Type | Required | What it is |
|---|---|---|---|
| `code` | integer |  |  |
| `details` | list of [protobufAny](#protobufany) |  |  |
| `message` | string |  |  |

### protobufAny

| Field | Type | Required | What it is |
|---|---|---|---|
| `@type` | string |  |  |

### Agent

Agent is one of a customer's agents.

| Field | Type | Required | What it is |
|---|---|---|---|
| `liveSessions` | integer |  |  |
| `name` | string |  |  |
| `owner` | string |  | The person the agent belongs to. |
| `staleSessions` | integer |  |  |

### Answer

Answer is a signed answer to a blocker.

| Field | Type | Required | What it is |
|---|---|---|---|
| `answerTime` | string |  |  |
| `answeredBy` | string |  | Who answered, as they are shown: answerer_kind "person" or "agent". |
| `answererKind` | string |  |  |
| `blockerId` | string |  |  |
| `expireTime` | string |  | When the answer stops holding. |
| `keyId` | string |  | The id of the broker's key that signed it, and the signature as the wait_for_answer tool returns it. |
| `level` | [Level](#level) |  |  |
| `option` | string |  | The option chosen, or empty; text is set when no option is. |
| `reason` | string |  | Why, as the answerer wrote it; it is not signed. |
| `signInMethod` | string |  | How they signed in: "oidc", "local-socket" or "agent-token", and when. |
| `signInTime` | string |  |  |
| `signature` | string |  |  |
| `text` | string |  |  |

### Blocker

Blocker is a question an agent raised. ListBlockers fills the fields up
to deadline_time only; GetBlocker fills them all.

| Field | Type | Required | What it is |
|---|---|---|---|
| `agent` | string |  |  |
| `answer` | [Answer](#answer) |  | Set when the blocker is answered. |
| `deadlineTime` | string |  | Not set when the agent gave no deadline. |
| `evidence` | list of [Evidence](#evidence) |  |  |
| `holdsUp` | string |  | What the blocker holds up. |
| `id` | string |  |  |
| `level` | [Level](#level) |  |  |
| `options` | list of string |  | Empty when the agent gave none: the answer is then free text. |
| `question` | string |  |  |
| `raiseTime` | string |  |  |
| `sessionId` | string |  |  |
| `state` | [BlockerState](#blockerstate) |  |  |

### BlockerState

BlockerState is where a blocker stands.

 - BLOCKER_STATE_OPEN: Not answered, and its deadline, if any, has not come.
 - BLOCKER_STATE_PAST_DEADLINE: Not answered, and its deadline has come: it can no longer be answered.

It is one of `BLOCKER_STATE_UNSPECIFIED`, `BLOCKER_STATE_OPEN`, `BLOCKER_STATE_ANSWERED`, `BLOCKER_STATE_PAST_DEADLINE`.

### CreateCustomerRequest

CreateCustomerRequest asks for a new customer.

| Field | Type | Required | What it is |
|---|---|---|---|
| `customerId` | string |  | The new customer's id: 1 to 63 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen. |

### Customer

Customer is one customer of the broker. Every record belongs to one.

| Field | Type | Required | What it is |
|---|---|---|---|
| `configured` | boolean |  | Set for a customer the broker's settings name, rather than one an admin created. |
| `createTime` | string |  | When an admin created it; not set for a customer the settings name. |
| `createdBy` | string |  | The admin who created it; empty for a customer the settings name. |
| `id` | string |  | The customer's id. |

### Delegation

Delegation lets a manager agent answer other agents' blockers.

| Field | Type | Required | What it is |
|---|---|---|---|
| `agent` | string |  | The manager agent. |
| `agents` | list of string |  | The agents whose blockers it may answer. |
| `expireTime` | string |  |  |
| `grantTime` | string |  |  |
| `grantedBy` | string |  | The admin who granted it, and when. |
| `id` | string |  |  |
| `inForce` | boolean |  | Whether it holds at the time of the call: neither expired nor revoked. |
| `maxLevel` | [Level](#level) |  | The highest level it may answer. |
| `revokeTime` | string |  | Set when it was revoked, with the admin who revoked it. |
| `revokedBy` | string |  |  |

### Evidence

Evidence is one piece of what an agent saw that led to a blocker.

| Field | Type | Required | What it is |
|---|---|---|---|
| `seenTime` | string |  |  |
| `source` | string |  | Empty when the agent gave none. |
| `text` | string |  |  |

### HealthResponse

HealthResponse is the broker's health.

| Field | Type | Required | What it is |
|---|---|---|---|
| `status` | [HealthResponseStatus](#healthresponsestatus) |  |  |

### HealthResponseStatus

Status is whether the broker serves calls.

 - STATUS_UNSPECIFIED: Not set; never sent.
 - STATUS_SERVING: The broker is serving calls.
 - STATUS_NOT_SERVING: The broker is running but stopping, and takes no new work.

It is one of `STATUS_UNSPECIFIED`, `STATUS_SERVING`, `STATUS_NOT_SERVING`.

### Level

Level is a blocker's level: who may answer it.

 - LEVEL_A: a rule
 - LEVEL_B: the judgment model
 - LEVEL_C: a manager agent or a person
 - LEVEL_D: only a person

It is one of `LEVEL_UNSPECIFIED`, `LEVEL_A`, `LEVEL_B`, `LEVEL_C`, `LEVEL_D`.

### ListAgentsResponse

ListAgentsResponse is a page of a customer's agents.

| Field | Type | Required | What it is |
|---|---|---|---|
| `agents` | list of [Agent](#agent) |  |  |
| `nextPageToken` | string |  | The token of the next page; empty after the last. |

### ListAnswersResponse

ListAnswersResponse is a page of the answers to a customer's blockers.

| Field | Type | Required | What it is |
|---|---|---|---|
| `answers` | list of [Answer](#answer) |  |  |
| `nextPageToken` | string |  | The token of the next page; empty after the last. |

### ListBlockersResponse

ListBlockersResponse is a page of a customer's blockers.

| Field | Type | Required | What it is |
|---|---|---|---|
| `blockers` | list of [Blocker](#blocker) |  |  |
| `nextPageToken` | string |  | The token of the next page; empty after the last. |

### ListCustomersResponse

ListCustomersResponse is a page of the customers.

| Field | Type | Required | What it is |
|---|---|---|---|
| `customers` | list of [Customer](#customer) |  |  |
| `nextPageToken` | string |  | The token of the next page; empty after the last. |

### ListDelegationsResponse

ListDelegationsResponse is a page of a customer's delegations.

| Field | Type | Required | What it is |
|---|---|---|---|
| `delegations` | list of [Delegation](#delegation) |  |  |
| `nextPageToken` | string |  | The token of the next page; empty after the last. |

### ListSessionsResponse

ListSessionsResponse is a page of a customer's agent sessions.

| Field | Type | Required | What it is |
|---|---|---|---|
| `nextPageToken` | string |  | The token of the next page; empty after the last. |
| `sessions` | list of [Session](#session) |  |  |

### Session

Session is one agent session.

| Field | Type | Required | What it is |
|---|---|---|---|
| `agent` | string |  |  |
| `doing` | string |  |  |
| `heartbeatInterval` | string |  | How often the agent was asked to heartbeat. |
| `id` | string |  |  |
| `label` | string |  | The agent's name for the session, and what it last said it was doing; either may be empty. |
| `lastSeenTime` | string |  | The time of the registration or of the last heartbeat. |
| `owner` | string |  | The person the agent belongs to. |
| `registerTime` | string |  |  |
| `stale` | boolean |  | Whether the broker has marked the session stale; the next heartbeat clears it. |
| `staleTime` | string |  | When the session goes stale unless a heartbeat comes first. |

### VersionResponse

VersionResponse is the version of the running binary.

| Field | Type | Required | What it is |
|---|---|---|---|
| `goVersion` | string |  | The Go version the binary was built with, such as go1.27.5. |
| `version` | string |  | The release version, such as v1.2.3, or "dev" for a local build. |
