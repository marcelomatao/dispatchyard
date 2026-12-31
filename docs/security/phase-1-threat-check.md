# Phase 1 threat check

> **Status:** Dispatchyard is a pre-release preview with no release and no outside
> security review yet. This page lists what is known to be open. Item 12, which let
> anyone keep everyone from signing in to a broker people reach over a network, is
> fixed since this check. In local mode, item 4 applies: every program of the
> owner's account acts as the operator.

Checked: 2026-12-18, against `main` at `4d76e7b`, plus the one fix made by this
check (below). Plan task P1-34.

This page takes each row of the design's threat table, says whether phase 1 covers
it, names the control as it is built and the tests that prove it, and lists what is
still open. Every claim was checked in the code, not taken from commit messages or
docs. Phase 1 is the log, the MCP server, the blockers board, people's sign-in,
agent tokens, signed answers, the live board, the event stream, the command line,
the Go SDK and the clients, and a first cluster install. It stands on phase 0 (the
log, the hash chain, customer ids, sealing, masking, the release pipeline).

Paths are under `internal/` unless they start otherwise. `I:` marks an integration
test (`-tags=integration`) and `E:` an end-to-end test (`-tags=e2e`, in
`test/e2e`); the rest are unit tests.

## Fixed by this check

- **A session's label and its heartbeat's "doing" text were stored unmasked.** Both
  are text from the agent, kept in the log in clear, shown on the board and sent on
  the event stream. They are now masked like a blocker's text
  (`agentsession/service.go`; test `TestRegisterAndHeartbeatMaskTheCorpus`). Commit
  `agentsession: mask secrets in a session's label and doing`.

## The threats

| # | Threat | Phase 1? | Control as built | Proved by | Open |
| --- | --- | --- | --- | --- | --- |
| T1 | **Forged approval**: an agent claims a person said yes | Yes | Only the broker signs answers, with Ed25519 over the blocker's id, customer and fingerprint (its masked text and evidence), level, option and text, the answerer (kind, issuer, subject, highest level), how and when they signed in, and an expiry of 1 s to 7 days (`blocker/answer`: `sign.go`, `fingerprint.go`, `SPEC.md`). Only the raising agent may wait for it (`blocker/answer/wait.go`). The level limits are fixed in code: D only a person, C a person or a delegated manager agent, A and B a person until phase 3 (`blocker/answer/limits.go`). Admins never answer (`identity/role`). Levels C and D need a sign-in from the last 10 minutes, on the board, the admin API and the CLI (`blocker/answer/person.go`). A manager agent answers only level C, only within an admin's delegation in force, never its own blocker (`blocker/delegation`, `transport/mcp/answertool.go`). The Go SDK checks key, blocker, fingerprint, signature, level and time before the agent sees an answer (`sdk/go`, `sdk/go/verify`). | `TestVerifyRefusesAForgedSignature`, `TestVerifyRefusesAnAnswerMovedToAnotherBlocker`, `TestVerifyRefusesChangedEvidence`, `TestVerifyRefusesAnAnswerOutsideItsTime`, `TestVerifyRefusesAnAnswerTheBrokerShouldNotHaveSigned`, `TestVectorsGiveTheirResult`, `TestKindMayAnswerIsFixed`, `TestNoWayToAnswerAboveTheAllowedLevel`, I: `TestIntegrationNoWayAboveTheLevelLimits`, `TestServiceWaitIsTheRaisingAgentsOnly`, `TestForPersonNeedsAFreshSignInForCAndD`, `TestAnswerFormNeedsAFreshSignInForCAndD`, `TestAnswerBlockerNeedsAFreshSignInForCAndD`, I: `TestIntegrationClusterAnswerNeedsARecentSignIn`, `TestAnswerRefusedForAnOldSignIn`, `TestMayAgentAnswerScopeAndLevel`, `TestOnlyAnAdminDelegates`, `TestAnswerToolRefuses`, `TestForgedAnswersNeverReachTheAgent`, I: `TestIntegrationAnAnswerSignedByAKeyNotPinnedIsRefused`, `TestCheckOnTheFixtures` | 3, 4, 6, 7, 8, 14 |
| T2 | **Talking the judgment agent round**: blocker text claims approval | Partly | The judgment agent is phase 3 (P3-07 to P3-09). In phase 1 no model answers: levels A and B go to a person (T1). Agent text is shown as text: every page and live fragment is escaped by `html/template`, links in it are plain text, never clickable; the pages run under a strict content security policy with no inline script and Trusted Types required (`transport/http/web.go`, `transport/http/web/static/board.js`). | `TestBoardShowsHostileAgentTextAsText`, `TestLiveFragmentsEscapeAgentText`, `TestBlockersPageEscapesTheQuestion`, `TestBlockerPageShowsEvidenceAsPlainText`, `TestBoardPagesAreUnderAStrictPolicy`, `TestBoardRequiresTrustedTypes`, `TestBoardScriptMakesOneTrustedTypesPolicy`, `TestBoardScriptBuildsNoHTML`, E: `TestE2EBoardShowsHostileTextInChrome` | 19 |
| T3 | **Teaching the broker a bad rule** | No, phase 3 | Rules and their confirmation are P3-01, P3-04, P3-05. Phase 1 has no rules; it only records answers. Duplicate blockers from one agent are dropped (`blocker/checks.go`). | `TestServiceRaiseDropsDuplicates`, `TestChecksDuplicate` | 9 |
| T4 | **Lying about resource use** | No, phase 2 | The node agent's own measurements and caps are P2-08, P2-10, P2-12. | — | — |
| T5 | **Using up the fleet** | No, phase 2 | Leases, quotas and admission are P2-02, P2-03. Phase 1 bounds what one request can cost: field sizes, 1 MiB request bodies, server timeouts, eight open `wait_for_answer` calls per agent, bounded `subscribe` calls and event streams per caller (`blocker/input.go`, `transport/http/gateway.go`, `transport/mcp/opencalls.go`). | `TestCheckLimits`, `TestNewServerSetsLimits`, `TestOpenCallsBoundEachAgent`, `TestSubscribeBoundsTheCallsOpenPerAgent`, `TestEventsBoundsTheStreamsOpenPerCaller`, `TestLiveStreamsAreBoundedAndClose`, `FuzzTools`, `FuzzRaise` | 5, 9, 10 |
| T6 | **Pretending to be an agent** (machines: phase 2, P2-09) | Yes, agents | Cluster mode: the MCP endpoint is an OAuth 2.1 resource server (`identity/agent`, `SPEC.md` maps each MCP authorization requirement to its test). Local mode: a socket only the owner's account can open, the peer's user id checked again on every connection (`identity/local`). A client can never choose its caller (`transport/mcp/caller.go`). The Host header must be the resource's host (`transport/mcp/https.go`). See "Agent tokens today" below for exactly what is checked. | I: `TestIntegrationRefusals`, `TestVerifyRefuses`, `TestGuardRefusesAnUnregisteredClient`, `TestGuardRefusesTooFewScopes`, `TestGuardNeverLogsTheToken`, I: `TestIntegrationClusterRefusesMCPRequests`, I: `TestIntegrationClusterChallengesAnAgentWithoutAToken`, I: `TestIntegrationAClientCannotChooseItsCaller`, `TestHTTPSHandlerRefusesAForeignHost`, I: `TestIntegrationAnotherUserIsRefused`, I: `TestIntegrationMCPSocketRefusesAnotherUser`, `TestListenRefusesAnOpenDir` | 2, 4, 22 |
| T7 | **Stealing model keys** | No, phase 2 | The vault plugin is P2-15; phase 1 holds no model keys. The broker's own secrets (master key, answer key, checkpoint key, client secret) are files the broker refuses to read when group or others may use them (`sealing/masterkey.go`, `blocker/answer/key.go`, `checkpoint/keys.go`, `config/secret.go`). | `TestLoadMasterKeyRefusesOpenPermissions`, `TestLoadKeyFileRefuses`, `TestLoadSignerRefusesOpenPermissions`, `TestLoadReadsClientSecretFile`, `TestSecretIsNeverShown` | 6, 15 |
| T8 | **Hiding what happened** | Yes | Every event is hash-chained to the one before; `dispatchyard log verify` names the first break (`eventlog/chain.go`, `verify`, `cli/logverify.go`). In Postgres the app role may only read and append (`store/postgres/migrations/0001_events.sql`). There is no delete call. Both servers sign checkpoints of the registry's log and every customer's, every 1000 events or 5 minutes and once more at a clean stop, and `log verify --checkpoints` checks the log against them (`checkpoint`, `server/checkpoints.go`, `cli/server.go`); see item 1. | `TestVerifyChainNamesTheFirstBrokenEvent`, `FuzzIntegrationTamper` (both stores), I: `TestIntegrationAppRoleCannotChangeEvents`, `TestLogVerifyNamesTheFirstBrokenEvent`, I: `TestIntegrationLogVerifyPostgres`, E: `TestE2ELogVerify`, `TestVerifyCatchesAChangedAndResealedLastEvent`, `TestVerifyFailsOnAForgedCheckpoint`, `TestLogVerifyChecksCheckpoints`, `TestRunnerTickTakesEachCustomersDueCheckpoints`, `TestRunnerRunTicksThenFlushesOnStop`, I: `TestIntegrationLocalTakesCheckpoints`, I: `TestIntegrationClusterWritesCheckpoints`, E: `TestE2ECheckpointsCatchARewrittenLog` | 1, 13 |
| T9 | **One customer seeing another's data** | Yes | A customer id on every event; Postgres row-level security, forced on the owner too, on the customer the transaction names, and the store refuses to run as a role that bypasses it (`store/postgres`). Blocker and answer text sealed with a key per customer, wrapped by the master key (`sealing`). Agents act only in their own customer: raise, wait, subscribe (`transport/mcp`). The event stream sends no sealed content and no actor (`feed`). | I: `TestIntegrationRowLevelSecurity`, I: `TestIntegrationNewRefusesRolesAboveThePolicy`, `TestDecryptWithTheWrongCustomerFails`, `TestWrappedKeyMovedToAnotherCustomerDoesNotUnwrap`, `TestOpenRefusesAnotherCustomersReader`, `TestServiceRaiseKeepsAgentsAndCustomersApart`, I: `TestIntegrationSubscribeKeepsEachAgentToItsCustomer`, `TestEventsSendsNoSealedContent`, `TestCloudEventOfARaisedBlockerHasNoSealedContent`, I: `TestIntegrationClusterRecordsAnAgentsSessionInItsCustomer` | 11, 15, 16 |
| T10 | **A bad plugin** | No, phase 2 | The plugin host, manifests and signatures are P2-14; the plugin kit and signing P5-05. Phase 1 has no plugins. | — | — |
| T11 | **A poisoned release** | Yes (built in phase 0 and P1-27) | Release binaries and image signed keylessly with cosign, Syft SBOMs, SLSA provenance, a second build compared byte for byte (`.github/workflows/release.yml`, `.goreleaser.yaml`). Every action pinned by commit SHA; `go.sum` checked, builds with `-mod=readonly`; govulncheck in the static layer; Dependabot with a 7-day cooldown; weekly Scorecard; the image distroless, non-root, run read-only in CI and scanned with Trivy (`ci.yml`, `deploy/container/Dockerfile`). | `release.yml` jobs `verify` and `reproduce`; `ci.yml` jobs `modules`, `image`, `release-config`; the static layer | 18 |
| T12 | **Secrets in blocker text** | Yes | Known key and token shapes are masked before a blocker, an answer's text and reason, or (since this check) a session's label and doing is stored or shown, and in every log line (`mask`, `blocker/raise.go`, `blocker/answer/sign.go`, `blocker/answer/record.go`, `observe`). Each field has a size limit. Blocker and answer text is then sealed per customer (T9). | `TestMaskCorpus`, `FuzzMask`, `TestRaiseMasksTheCorpusInEveryFreeTextField`, `TestStoredBytesHoldNoPlainText`, `TestSignMasksTheText`, `TestRecordMasksTheReason`, `TestRegisterAndHeartbeatMaskTheCorpus`, `TestHandlerMasksEveryLoggedCorpusKey`, `TestNewLoggerMasks`, `TestCheckErrorsHoldNoInputText` | 15, 20 |

## Agent tokens today

Plan task P1-05 is built: agents get tokens from the team's own provider with
client credentials, and the provider tested end to end is Keycloak (E:
`TestE2EAgentTokensFromKeycloak`, set up as `docs/agent-tokens.md` shows). Keycloak
meets every check below with the broker unchanged. Dex cannot be used for agent
tokens: it puts no scope in client-credentials tokens, so each would get
`403 insufficient_scope`, and the scope check stays as it is. What the MCP endpoint
enforces on `main` now (`identity/agent`):

- **Enforced:** the token only in the `Authorization` header; a JWT signed with an
  asymmetric key, with a `kid`, from the key set of one of `agent_auth_servers`
  (`alg: none` and HMAC refused); `iss` one of those servers; `aud` exactly
  `mcp_resource`; `exp` present and not past, `nbf` passed (30 s of skew); `typ`, if
  present, `at+jwt` or `JWT`; at most 16 KiB; the client (`client_id`, else `azp`,
  else `sub`) registered at that issuer in `agents_file`; the scope
  `dispatchyard:agent` in `scope` or `scp`. The header is removed before the tools
  run, and tokens are never logged. Against Keycloak's real tokens, E:
  `TestE2EAgentTokensFromKeycloak` shows a registered client with the scope let in,
  and `403 insufficient_scope` without the scope, `401` for another audience, `403`
  for a client not in `agents_file` and `401` once expired.
- **Not enforced:** a ceiling on a token's lifetime (any future `exp` is taken);
  revocation (a stolen token works until it expires); sender-constrained tokens
  (DPoP or mTLS). The provider sets the lifetime; `docs/agent-tokens.md` asks for
  minutes, not days.

## Controls the table relies on

- **Safe defaults.** Cluster mode will not start without TLS (1.3 only) and people's
  sign-in, a roles file and the agents settings; local mode refuses any listen or
  metrics address off loopback (`config/config.go`, `server/cluster.go`,
  `server/server.go`; `TestValidateRefusesUnsafeSettings`,
  `TestRunServerRefusesUnsafeSettings`, I: `TestIntegrationClusterRefusesOldTLS`,
  I: `TestIntegrationClusterHasNoPlainHTTP`, `TestCheckLoopback`).
- **Every call and page checks its role, deny by default** (`identity/role`,
  `transport/grpc/auth.go`, `transport/http/web.go`; I:
  `TestIntegrationEveryEndpointAgainstEveryRole`, I:
  `TestIntegrationEveryWebRouteAgainstEveryRole`, `TestEveryMethodHasAPermission`,
  `TestEveryWebRouteHasAPermission`).
- **Cross-site requests.** The board's writes need Go's cross-origin protection and
  the session's form token; cookies are `__Host-`, `Secure`, `HttpOnly`,
  `SameSite=Lax`; the admin API and the event stream take only a bearer ID token,
  never the cookie (`transport/http`, `identity/oidc`, `server/cluster_admin.go`;
  `TestWebRefusesCrossSiteWrites`, `TestEveryWriteRouteRefusesForgedPosts`,
  `TestLogoutRefusesAPostWithoutTheFormToken`, E: `TestE2EBoardHardening`).
- **People's sign-in** uses OpenID Connect with PKCE, state and nonce, each sign-in
  usable once (`identity/oidc`; `TestCallbackRefuses`, `TestCallbackWorksOnce`, E:
  `TestE2ESignInRefusesATamperedState`). The CLI keeps its ID token in an owner-only
  file (`cli/token.go`; `TestTokenLoadRefuses`).

## Open items

Severity is for a cluster broker that one team uses, as phase 1 deploys it.

1. **Checkpoints stay on the broker's own disk.** **Medium.** *Fixed since this
   check:* both servers now run the checkpointer (P0-13). A local broker makes its
   key, `checkpoint.key` with `checkpoint.pub`, and the folder `checkpoints/` in its
   data dir on the first start; a cluster broker refuses to start without the
   settings `checkpoint_key_file` and `checkpoint_dir`, and never makes the key,
   which the operator makes with `dispatchyard keys checkpoint --out ID.key`.
   Errors writing a checkpoint are logged and counted
   (`dispatchyard_checkpoint_errors_total`) and do not stop the broker. So a
   rewrite of the events table, with the hashes recomputed, no longer passes
   `log verify --checkpoints`. **Still open:** whoever can also write the
   checkpoint folder, or read the key, can rewrite the checkpoints too; copying
   them off the server to a write-once store is P2-19. Cluster mode serves no
   metrics page yet, so there the failures are only logged.
2. **Agent tokens have no lifetime ceiling, revocation or sender constraint.**
   **Medium.** P1-05 is built and tested with Keycloak (see "Agent tokens today").
   A token works until its own `exp`, however far off; a stolen one cannot be
   revoked at the broker; and it is not bound to the agent that got it (no DPoP or
   mTLS). Providers without a scope claim in client-credentials tokens, such as Dex,
   stay refused by design. Not part of P1-05; not planned without the maintainer's
   word.
3. **Only Go agents check answers.** **Medium.** *Fixed since this check:* Python
   and TypeScript agents now check answers too. The Python client
   (`clients/python`, P1-24) and the TypeScript client (`clients/typescript`,
   P1-25) check every answer as SPEC.md says, against keys the agent pins, before
   `wait_for_answer` returns it, and refuse a forged, moved, changed, expired or
   too-low answer with the fixtures' verdict. Each reaches every verdict of the
   shared fixtures (`testdata/clients/answers.json`) and runs against a real local
   broker in its own CI job (`client-python.yml`, `client-typescript.yml`). **Still
   open:** an agent that reads `wait_for_answer` without one of the clients must
   still check the signature on its own.
4. **In local mode, every process of the owner's account is both agent and
   operator.** **High under the design's assumption that any agent may be broken.**
   The admin socket gives the owner's processes the local owner role, which answers
   every level, with a sign-in that is always fresh; so an agent running as that
   user can answer its own level D blocker, and the answer is validly signed. Agents
   under another account cannot reach the socket at all. This is how local mode is
   designed (one user); it should be stated in the docs. Not planned.
5. **No rate limits on agents' calls.** **Medium.** `register`, `heartbeat`,
   `raise_blocker` and `subscribe` have size and concurrency bounds but no rate
   limit, per agent or per customer. Each `register` adds a session that stays in
   memory for good (item 10). Not planned: P2-03 covers lease quotas only.
6. **No answer-key rotation.** **Medium.** The broker loads one answer key and
   publishes only it, though the key-set format holds up to 16. Replacing the key
   makes every outstanding answer unverifiable, and a leaked key cannot be retired
   gracefully. The key lives in a file; a cloud key service is not supported. Not
   planned (the vault, P2-15, covers the key's storage, not rotation).
7. **The answerer's name and subject stay in clear in answer events.** **Medium.**
   `answered_by` and the actor hold the person's name (often an email), and the
   signature token holds their issuer and subject; only the option, text and reason
   are sealed. Destroying a customer's key does not remove them. Must be settled by
   P5-07 (removal by key destruction).
8. **The CLI's ID token cannot be revoked.** **Low.** It works on the admin API
   until it expires at the provider; signing out of the board does not end it. Not
   planned.
9. **The board can be flooded.** **Medium.** An agent can raise many blockers that
   differ by a word: the duplicate check drops only identical ones, and nothing
   limits how many an agent raises. Not planned (rules in phase 3 learn from
   answers, not raises).
10. **Views grow without bound.** **Medium.** The in-memory views of sessions,
    blockers, delegations and customers never drop an entry; stale sessions and
    answered blockers stay for the life of the process, and every admin list call
    copies the whole list before paging. With item 5, one agent can grow the
    broker's memory and start-up time. The load tests (P5-09) showed it. *Fixed
    since this check for sessions and leases:* a view keeps the live ones and the
    latest of the others (`internal/agentsession/view.go`, `internal/lease/forget.go`).
    Blockers, delegations and customers are still kept, and a broker still reads
    the whole log when it starts.
11. **People's roles are broker-wide.** **Medium on a shared broker, none for one
    team.** A role from the roles file applies to every customer: any viewer reads
    every customer's board and event stream (unsealed parts), any admin manages
    every customer. Covered by P5-06.
12. **Sign-in can be blocked by anyone, and is lost on restart.** **Medium.**
    *Fixed since this check:* a sign-in under way travels sealed in its cookie,
    under a key derived from the master key, so `/auth/login` keeps nothing on the
    server, no number of requests keeps anyone out, and every broker finishes the
    sign-ins another started. In cluster mode people's sessions are kept in
    Postgres, under the SHA-256 of each session id, so a restart signs no one out,
    every broker (P2-21) accepts them, and a sign-out on one broker ends the
    session on all of them; expired sessions are cleared. Local mode, one process,
    keeps them in memory as before. What was found:
    `/auth/login` needs no sign-in and had no rate limit; each request held one of
    10 000 places for 10 minutes, so about 17 requests a second kept everyone out,
    and sessions lived in memory only.
13. **Who may act is not in the log.** **Medium.** The agents file and the roles
    file are read at start; adding an agent, changing its customer or giving a group
    a role leaves no event, so the log does not show who was allowed to act when.
    Delegations and customers are events. Not planned.
14. **One admin can widen who answers level C.** **Low.** A delegation is one
    admin's act, with no second person, so a stolen admin login plus a manager
    agent's client credentials can approve level C. Level D stays a person's. By
    design (P1-11); not planned.
15. **The Postgres connection need not use TLS.** **Medium.** The broker takes any
    `postgres_dsn`; nothing requires `sslmode=verify-full`, so sealed and clear event
    data and the database password may cross the network unprotected. *Fixed for
    chart installs (P1-28):* the Helm chart builds the broker's and the migrate Job's
    Postgres URLs itself and refuses to render unless `postgres.sslmode` is
    `verify-full`, with an optional CA Secret for `sslrootcert`; only
    `postgres.allowInsecureSSLModeForTests` allows another mode. The URLs name no
    password: each pod gets its role's password from a Secret as `PGPASSWORD`. The
    chart's install test connects with `verify-full` to a Postgres whose certificate
    the test's own CA signed. **Still open:** a broker started without the chart still
    takes any `postgres_dsn`; the database setup is P1-29.
16. **Session labels and "doing" text are not sealed.** **Low.** They are masked
    (fixed above) but kept in clear, and survive a customer's key destruction. Not
    planned.
17. **Admin list calls page by offset.** **Low.** A page token is an offset into a
    list rebuilt on each call, so an item added or removed between pages makes the
    next page skip or repeat one. Correctness only; no data crosses customers. Not
    planned.
18. **Supply chain leftovers.** **Low.** *Fixed since this check:* GitHub's dependency
    review, named in P0-02, runs on every pull request since 2026-12-22. It is not
    a required check yet, so it informs the review and blocks nothing. *Fixed since
    this check (P1-28):* the Helm chart's network policies deny every pod of the
    release all traffic but the broker's HTTPS port from the listed sources, and DNS,
    Postgres and the token issuers out; its pods meet the restricted Pod Security
    Standard, which the install test proves by installing into a namespace that
    enforces it and checking in the container runtime that the broker runs as
    65532:65532 on a read-only root filesystem. Helm, kind and every image the test
    uses are pinned by SHA-256 or digest. The keys reach the broker on any
    Kubernetes version: an init container, as the broker's user, copies them from
    the Secret into an in-memory folder with mode 0400, which the install test
    checks on Kubernetes 1.37 under kind, with no feature gate; it first passed
    in CI on 2026-12-21. Other Kubernetes versions are not tested.
19. **Links in agent text are not marked.** **Low.** They are shown as plain text and
    never clickable, which is what P1-16 asks; the design also asks that they be
    marked as links so people notice them. Not planned.
20. **Masking knows only known shapes.** **Low.** A secret of a shape the corpus does
    not hold is stored as written (sealed, for blocker and answer text) and shown to
    people. Inherent; the corpus grows as shapes are found.
21. **Cluster gRPC runs through `grpc.Server.ServeHTTP`.** **Low.** It shares the
    HTTPS listener with the board and MCP, but grpc-go marks it experimental, and
    some server options (such as keepalive enforcement) do not apply to it. Not
    planned.
22. **Local mode opens loopback TCP ports.** **Low.** By default a local broker
    listens on `127.0.0.1:7070` (gRPC) and `127.0.0.1:7080` (JSON), where only
    Health and Version answer; every other call is refused because it did not come
    through the socket. The design says local mode opens no port. Covered by P5-01
    (local mode for anyone) if it removes them.
