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

## POST /v1/customers/{customerId}/blockers/{blockerId}:overrule

OverruleAnswer puts the calling person's answer in place of the one a
blocker has, whoever gave that, and returns the new one signed. The
caller names the answer they read, and is refused when the blocker has
another by now. It needs what AnswerBlocker needs, but for the
deadline, which does not matter. A rule's version stops once people
have overruled two of its answers.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `blockerId` | path | string | yes |  |
| `body` | body | [OverruleAnswerBody](#overruleanswerbody) | yes |  |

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

## GET /v1/customers/{customerId}/learned-values

ListLearnedValues lists what the broker learned from a customer's log,
and how much stands behind each value.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `pageSize` | query | integer |  | The most values to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListLearnedValuesResponse](#listlearnedvaluesresponse).

## POST /v1/customers/{customerId}/learned-values:rollback

RollBackLearnedValue takes the version in force out of force and puts
the one before it back, or none: then what is fixed applies. Admins only.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `body` | body | [RollBackLearnedValueBody](#rollbacklearnedvaluebody) | yes |  |

Gives back [RollBackLearnedValueResponse](#rollbacklearnedvalueresponse).

## GET /v1/customers/{customerId}/rules

ListRules lists a customer's rules: what each answers, the version that
waits for a person to confirm it, and the one that people overruled.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `pageSize` | query | integer |  | The most rules to return: 100 when not set, 1000 at most. |
| `pageToken` | query | string |  | The next_page_token of the page before, to get the next one. |

Gives back [ListRulesResponse](#listrulesresponse).

## POST /v1/customers/{customerId}/rules

ProposeRules proposes rules, which answer nothing until a person
confirms them: a new rule, or a new version of the rule there is for the
same kind and repository. A rule that is there as it is given is left
alone, and so is every rule the request does not name. For admins, and
operators who may answer level A.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `body` | body | [ProposeRulesBody](#proposerulesbody) | yes |  |

Gives back [ProposeRulesResponse](#proposerulesresponse).

## POST /v1/customers/{customerId}/rules/{ruleId}:confirm

ConfirmRule puts the version that waits in force: from then on it answers
blockers of level A in the caller's name. Only an operator who is not an
admin may, and who may answer level A.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `ruleId` | path | string | yes |  |
| `body` | body | [ConfirmRuleBody](#confirmrulebody) | yes |  |

Gives back [DecideRuleResponse](#decideruleresponse).

## POST /v1/customers/{customerId}/rules/{ruleId}:reject

RejectRule drops the version that waits. For admins, and operators who
may answer level A.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `ruleId` | path | string | yes |  |
| `body` | body | [RejectRuleBody](#rejectrulebody) | yes |  |

Gives back [DecideRuleResponse](#decideruleresponse).

## POST /v1/customers/{customerId}/rules/{ruleId}:remove

RemoveRule ends the rule that is in force, or that people overruled. For
those who may reject.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `ruleId` | path | string | yes |  |
| `body` | body | [RemoveRuleBody](#removerulebody) | yes |  |

Gives back [DecideRuleResponse](#decideruleresponse).

## POST /v1/customers/{customerId}/rules/{ruleId}:rollback

RollBackRule puts the version before the one in force, or before the one
people overruled, back in force. For those who may confirm.

| Parameter | Where | Type | Required | What it is |
|---|---|---|---|---|
| `customerId` | path | string | yes |  |
| `ruleId` | path | string | yes |  |
| `body` | body | [RollBackRuleBody](#rollbackrulebody) | yes |  |

Gives back [DecideRuleResponse](#decideruleresponse).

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

### ConfirmRuleBody

DecideRuleRequest names a version of a rule, as the caller read it. When
the rule has changed since, the call is refused as FAILED_PRECONDITION.

| Field | Type | Required | What it is |
|---|---|---|---|
| `version` | integer |  |  |

### CreateDelegationBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `agent` | string |  | The manager agent: a registered agent of the customer. |
| `agents` | list of string |  | The registered agents of the customer whose blockers it may answer, 1 to 64 of them, never the manager agent itself. |
| `expireTime` | string |  | When the delegation ends; required. |
| `maxLevel` | [Level](#level) |  | The highest level it may answer: A, B or C. |

### OverruleAnswerBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `option` | string |  | The new answer, as in AnswerBlocker. It must say something else. |
| `reason` | string |  |  |
| `signature` | string |  | The signature of the answer to overrule, as GetBlocker returned it. |
| `text` | string |  |  |
| `ttl` | string |  |  |

### ProposeRulesBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `rules` | list of [RuleText](#ruletext) |  | 1 to 256 rules, no two for one kind and repository. |

### RejectRuleBody

DecideRuleRequest names a version of a rule, as the caller read it. When
the rule has changed since, the call is refused as FAILED_PRECONDITION.

| Field | Type | Required | What it is |
|---|---|---|---|
| `version` | integer |  |  |

### RemoveRuleBody

DecideRuleRequest names a version of a rule, as the caller read it. When
the rule has changed since, the call is refused as FAILED_PRECONDITION.

| Field | Type | Required | What it is |
|---|---|---|---|
| `version` | integer |  |  |

### RevokeDelegationBody

Nothing.

### RollBackLearnedValueBody

| Field | Type | Required | What it is |
|---|---|---|---|
| `loop` | string |  | The value, as ListLearnedValues names it. |
| `of` | list of string |  |  |
| `version` | integer |  | The version in force, as the caller read it. When another one is in force by now, the call is refused as FAILED_PRECONDITION. |

### RollBackRuleBody

DecideRuleRequest names a version of a rule, as the caller read it. When
the rule has changed since, the call is refused as FAILED_PRECONDITION.

| Field | Type | Required | What it is |
|---|---|---|---|
| `version` | integer |  |  |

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
| `kind` | string |  | What a rule must cover to answer it; each empty when the agent gave none. |
| `level` | [Level](#level) |  |  |
| `options` | list of string |  | Empty when the agent gave none: the answer is then free text. |
| `question` | string |  |  |
| `raiseTime` | string |  |  |
| `repo` | string |  |  |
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

### DecideRuleResponse

DecideRuleResponse has no fields.

Nothing.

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

### LearnedValue

LearnedValue is what the broker learned about one thing.

| Field | Type | Required | What it is |
|---|---|---|---|
| `before` | [LearnedVersion](#learnedversion) |  | The version that RollBackLearnedValue would put back. |
| `loop` | string |  | What learned it, such as sizes, and what about. |
| `now` | [LearnedVersion](#learnedversion) |  | The version in force; not set when every one was rolled back. |
| `of` | list of string |  |  |
| `rollBackTime` | string |  |  |
| `rolledBackBy` | string |  | The admin who last rolled it back, and when. |
| `used` | boolean |  | Whether the broker's lease policy uses it. |

### LearnedVersion

LearnedVersion is one version of a learned value.

| Field | Type | Required | What it is |
|---|---|---|---|
| `learnTime` | string |  |  |
| `runs` | integer |  | How many runs it was learned from, and why it is so. |
| `value` | string |  | The value, in words. |
| `version` | integer |  |  |
| `why` | string |  |  |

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

### ListLearnedValuesResponse

ListLearnedValuesResponse is a page of a customer's learned values.

| Field | Type | Required | What it is |
|---|---|---|---|
| `nextPageToken` | string |  | The token of the next page; empty after the last. |
| `values` | list of [LearnedValue](#learnedvalue) |  |  |

### ListRulesResponse

ListRulesResponse is a page of a customer's rules.

| Field | Type | Required | What it is |
|---|---|---|---|
| `nextPageToken` | string |  | The token of the next page; empty after the last. |
| `rules` | list of [Rule](#rule) |  |  |

### ListSessionsResponse

ListSessionsResponse is a page of a customer's agent sessions.

| Field | Type | Required | What it is |
|---|---|---|---|
| `nextPageToken` | string |  | The token of the next page; empty after the last. |
| `sessions` | list of [Session](#session) |  |  |

### ProposeRulesResponse

ProposeRulesResponse says what came of a proposal.

| Field | Type | Required | What it is |
|---|---|---|---|
| `proposed` | integer |  | How many of the rules wait to be confirmed because of it. |

### RollBackLearnedValueResponse

RollBackLearnedValueResponse has no fields.

Nothing.

### Rule

Rule is a customer's rule for one kind of blocker in one repository. At
least one of in_force, waiting and stopped is set.

| Field | Type | Required | What it is |
|---|---|---|---|
| `before` | [RuleVersion](#ruleversion) |  | The version that RollBackRule would put back. |
| `id` | string |  |  |
| `inForce` | [RuleVersion](#ruleversion) |  | The version that answers. |
| `stopped` | [RuleVersion](#ruleversion) |  | The version that answered until people overruled it twice. |
| `waiting` | [RuleVersion](#ruleversion) |  | The version that waits for a person to confirm it. |

### RulePolicy

RulePolicy is a policy that chooses a rule's answer for each blocker.

| Field | Type | Required | What it is |
|---|---|---|---|
| `language` | string |  | The language, such as cedar: the broker needs a policy plugin for it. |
| `text` | string |  |  |

### RuleText

RuleText is what a rule says. Its fields are those of a rule file.

| Field | Type | Required | What it is |
|---|---|---|---|
| `answer` | string |  | The option it answers with; empty when a policy chooses. |
| `kind` | string |  | The kind and the repository of the blockers it answers, letter for letter as agents name them. |
| `options` | list of string |  | Every option the blocker must offer, in any order. |
| `policy` | [RulePolicy](#rulepolicy) |  | What chooses the option instead of answer. |
| `reason` | string |  | Shown with the answer; it may be empty. |
| `repo` | string |  |  |

### RuleVersion

RuleVersion is one version of a rule.

| Field | Type | Required | What it is |
|---|---|---|---|
| `confirmTime` | string |  |  |
| `confirmedBy` | string |  | Who confirmed it, and when; not set for one that waits. |
| `fromBlockerIds` | list of string |  |  |
| `overruledAnswers` | integer |  | How many of its answers people overruled. |
| `proposeTime` | string |  |  |
| `proposedBy` | string |  | Who proposed it; empty when the broker did, from people's answers to the blockers from_blocker_ids. |
| `rule` | [RuleText](#ruletext) |  |  |
| `version` | integer |  |  |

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
