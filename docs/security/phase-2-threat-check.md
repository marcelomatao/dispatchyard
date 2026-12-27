# Phase 2 threat check

> **Status:** Dispatchyard is a pre-release preview with no release and no outside
> security review yet. This page lists what phase 2 built against the design's threat
> table and what is known to be open. Some open items found by this check are left
> off this page until they are fixed, as `SECURITY.md` and the project's review
> rules ask for problems that are not fixed yet. The maintainer has the full list.
> Gate 2 is the maintainer's decision; this page does not pass it.

Checked: 2026-12-23, against `main` at `4e673f7`, whose required CI jobs passed.
Plan tasks P2-01 to P2-26, less P2-23 and P2-24, which change code outside this
repository. P2-21, the chart with two or more brokers, merged after that as #43
(`e1f0c31`) and is checked in its own section below.

This page takes each row of the design's threat table, says what phase 2 changed,
names the control as it is built and the tests that prove it, and lists what is
still open. Every claim was checked in the code, not taken from commit messages or
docs. Phase 2 is leases and the queue, admission and the lease policy, machines and
model accounts, node agents (reports, caps, outages, Kubernetes), machines joining
with a one-time code, the plugin host, the OpenBao vault and model keys, the Slack
notifier, the ssh and Kubernetes runners and steps through the broker, the contract
suites for plugins, checkpoint copies under a write-once lock, one leader with fenced
writes, the board's lease pages, and the change size sent with a release. It stands
on phase 1 (`phase-1-threat-check.md`).

Paths are under `internal/` unless they start otherwise. `I:` marks an integration
test and `E:` an end-to-end test; a CI job in brackets is the only place a test
runs. In the last column, a number is an open item below and "P1:" an open item of
the phase 1 page that still applies.

## The threats

| # | Threat | Phase 2? | Control as built | Proved by | Open |
| --- | --- | --- | --- | --- | --- |
| T1 | **Forged approval** | Partly | No new way to answer a blocker: no new `admin.proto` method; the new MCP tools are `request_lease` and `release`. The one new answer is an operator's keep or release, for the owner, of a silent agent's lease, `POST /board/leases/{id}/keep` and `/release`: `role.Answer` (admins never), the session's form token compared in constant time, Go's cross-origin check, refused unless the owner was asked (`l.Asked`), actor `person:NAME` logged (`transport/http/leases_answer.go`, `web.go`, `lease/liveness.go`). No fresh sign-in, by design. Taking room back never sends a stop (`lease/takeback.go`). | `TestLeasesPageAnswersForTheOwner`, `TestTheOwnerAnswers`, `TestASilentAgentsOwnerIsAsked`, `TestViewRefusesAnswersForLeasesThatHoldNoRoom`, `TestTakeBackSendsNoStop`, `TestEveryWriteRouteRefusesForgedPosts`, `TestEveryPostFormSendsTheFormToken`, `TestGetRoutesChangeNothing`, I: `TestIntegrationEveryWebRouteAgainstEveryRole` | P1: 3, 4, 6 to 8, 14 |
| T2 | **Talking the judgment agent round** | Partly | Still no model answers. The new pages `leases.html`, `machines.html`, `join.html` use the same `html/template` board, and `withSecurityHeaders` puts the strict policy on every response (`transport/http/web.go`). A step's repository and command are masked at request (`lease/service.go`). Slack escapes `& < >`, so no mention or link can be made, and sends no evidence (`plugins/slack/slack.go`). | `TestLeasesPage`, `TestMachinesPage`, `TestJoinPage`, `TestEveryWebResponseCarriesTheSecurityHeaders`, `TestRequestChecksAndMasksTheStep`, `TestMessage`, `TestRaisedSendsWhatNeedsAPerson`, E: `TestE2EBoardInABrowser` (opens the leases page) | P1: 19 |
| T3 | **Teaching the broker a bad rule** | No, phase 3 | Unchanged from phase 1. | — | — |
| T4 | **Lying about resource use** | Partly | The node agent measures memory, disk, processor and graphics cards itself (`node/meter_linux.go`, `node/parse.go`) and reports over mTLS; the room is recorded as the machine its certificate names (`node/report.go`). The broker refuses a report that cannot be true (`resource/check.go`). The peak is read from the step's cgroup by the node agent (`node/cgroup.go`, `node/capsock.go`, `node/pods.go`) or a runner plugin (`steprun`), recorded once (`lease.Measured`), and kept through an outage (`node/pending.go`). The agent's `used` at release is stored and read by nothing; its change size is shown on the board only (`lease/view.go`, `lease/sizes.go`). | `TestReportHandler`, `TestMeasure`, `TestStartOnAndMeasured`, `TestStartOnRunner`, `TestLeasesHandler`, `TestAnOutageLiftsNoCapAndLosesNoPeak`, `TestARestartedAgentWatchesItsSteps`, `TestReleaseRecordsTheClaimedChange`, `TestViewRefusesOddClaims`, I: `TestIntegrationCapsHoldAStepAtItsCap` [caps], I: `TestIntegrationCapsThroughAnOutage` [caps] | 5 |
| T5 | **Using up the fleet** | Yes | Six states; a grant lapses if its step does not start (`lease/state.go`, `lease/moves.go`). Admission in code: free memory and disk less ungranted room, tight bands with a gap (90/80), at most 4 leases holding room per agent and 32 per customer (`lease/admit.go`, `lease/policy.go`). The lease policy file is checked at start (`config/leases.go`). The queue goes by urgency then age, and the leader's sweep re-admits (`lease/queue.go`, `server/sessions.go`). A silent agent's owner is asked and nothing is taken without asking (`lease/liveness.go`); a tight machine's owners are asked and no stop is ever sent (`lease/takeback.go`). | `TestAdmitKeepsThePerAgentAndPerCustomerLimits`, `TestAdmitNeverPassesABand`, `TestBandsDoNotFlap`, `TestAdmitCountsTheRoomOfGrantsTheReportCannotShow`, `TestAdmitPassesAStepThatDoesNotFit`, `TestMoves`, `TestServiceMovesALease`, `TestServiceRefusesMoves`, `TestServiceLapsesGrants`, `TestQueueOrdersByUrgencyThenAge`, `TestRequestWaitsBehindTheQueue`, `TestRequestNeedsALiveSessionOfTheAgent`, `TestTakeBackFromATightMachine`, `TestSweeperAsksTheOwnersOfSilentAgents`, `TestSweeperGrantsQueuedSteps`, `TestSweeperTakesBackFromTightMachines`, `TestLeaseToolsActForTheCaller`, `TestRequestLeaseDecidesByTheServersPolicy`, `TestRunServerRefusesABadLeasePolicyFile` | P1: 5, 9, 10 |
| T6 | **Pretending to be a machine** | Yes | An admin's one-time code: 160 random bits, only its SHA-256 kept, 10 minutes by default and at most 1 hour, used once (`join/service.go`, `join/join.go`). It is traded for a 1-hour client certificate (ECDSA P-256/P-384 or Ed25519) with the SPIFFE ID `spiffe://TD/customer/C/machine/N` (`identity/machine`); only the machine's latest certificate may renew (`join/renew.go`, `join/renewer.go`). Every machine route checks the chain and takes customer and name from the ID, never the request, over TLS 1.3 (`node/report.go` `authenticate`, `server/machines.go`). A machine starts, measures and reads pods of its own leases only (`node/leases.go`). The node agent pins the broker's CA (`--broker-ca`) and keeps its identity in a 0600 file in a 0700 folder (`join/files.go`). Its socket caps only the process the kernel names (`peercred`, `node/capsock.go`); its API runs and stops nothing. On Kubernetes, `deploy/helm/dispatchyard-node` joins in an init container (`node join --code-file --once`) and the agent holds pods the runner placed (`lease/pods.go`, `node/pods.go`). | `TestJoin`, `TestRenew`, `TestKeepRenewed`, `TestMakeCode`, `TestHandlerRefusesBadRequests`, `TestIssueAndVerify`, `TestIssueRefuses`, `TestIDAndParse`, `TestSaveAndLoadIdentity`, `TestPodsHandler`, `TestNodeJoin`, `TestMachinesServeJoins`, `TestRunServerRefusesAMachineCAOthersCanRead`, `TestTheAgentCapsTheProcessThatAsks`, `TestPID`, `TestTheNodeAgentsAPIIsListed`, `TestTheNodeAgentRunsAndStopsNothing`, `TestPlacedRecordsARunningLeasesPod`, `TestTheAgentHoldsItsLeasesPods`, I: `TestIntegrationJoiningAMachine`, I: `TestIntegrationANodeAgentJoinsAndReports`, I: `TestIntegrationTheAgentHoldsARealPod` [kubernetes-runner], `deploy/helm/node-tests/test-render.sh` | 2 |
| T7 | **Stealing model keys** | Yes | `dispatchyard exec --lease ID -- CMD` posts to `/leases/v1/start`, behind the MCP endpoint's checks on HTTPS and owner-only on the socket (`transport/mcp/leasestart.go`). `modelkey.Start` checks it is the caller's own granted lease, then asks the vault plugin; with no key nothing starts; a key for a lease that cannot start is revoked, and one that cannot be revoked is named in the log (`modelkey`). The plugin wraps the key at once and returns only the wrap, key id and expiry; it refuses engines whose keys never expire, and revokes only its engines' key ids (`plugins/openbao/vault.go`). `exec` trades the wrap itself, refuses a vault that is not https or loopback http, and puts the key only in CMD's environment, refusing `PATH`, `LD_*` and `DYLD_*` names (`cli/execkey.go`). The leader's sweep revokes released leases' keys (`RevokeReleased`). An http `vault_address` is refused. The answer key and the Postgres password can come from the vault; the master, checkpoint and CA keys stay files. | `TestStartIssuesAndReleaseRevokes`, `TestVaultFailures`, `TestAFailedRevokeEndsThePass`, `TestAnotherAgentGetsNoKey`, `TestAKeyForALeaseThatCannotStartIsRevoked`, `TestAKeyThatCannotBeRevokedIsNamed`, `TestIssueKeyWrapsTheKey`, `TestIssueKeyRefuses`, `TestIssueKeyRevokesAKeyItCannotWrap`, `TestRevokeKeyRevokesOnlyKeys`, `TestUnwrapKeyRefusesPlainHTTP`, `TestKeyEnv`, `TestExecPutsAModelCallsKeyInItsEnvironment`, `TestExecModelCallRefusals`, `TestValidateVaultAddress`, I: `TestIntegrationAModelCallsKeyReachesOnlyItsStep` [vault], I: `TestIntegrationAKeyStopsWorkingWhenItsLeaseEnds` [vault], I: `TestIntegrationTheBrokersSecretsComeFromOpenBao` [vault], I: `TestIntegrationOpenBaoPassesTheVaultContract` [vault] | P1: 6, 15 |
| T8 | **Hiding what happened** | Yes | Every lease move (`requested`, `queued`, `granted`, `started`, `released`, `taken_back`, `owner_asked`, `kept`, `change_claimed`, `measured`, `placed`, `key_issued`, `key_revoked`), machine and account reports and the join events (the code only as its hash) go through the same hash-chained append. Checkpoints are copied to S3 with `IfNoneMatch: *` under object lock in COMPLIANCE mode, and the broker refuses a bucket without object lock (`checkpoint/locked.go`, `config/checkpointcopy.go`). One leader, a Postgres row with a term; the sweep and checkpoint work run through `leader.Fenced`, which checks the term in the same transaction as the append (`leader/fence.go`, `store/postgres/store.go`, `server/leading.go`). | `TestEventDataIsTheDocumentedJSON`, `TestEventsAreValid`, `TestNewLockedCopyRefuses`, `TestRunServerChecksTheCheckpointCopy`, I: `TestIntegrationLockedCopies` [object-store], I: `TestIntegrationCheckpointsAreCopiedToALockedBucket` [object-store], `TestFenced`, `TestOneLeaderAndATakeOverWhenItPauses`, `TestALeaderThatCannotRenewStops`, `TestLeadingRunsTheWorkWhileLeading`, I: `TestIntegrationFencedAppends`, I: `TestIntegrationAPausedLeaderGrantsNothing` | P1: 13 |
| T9 | **One customer seeing another's data** | Yes | Machines are named by customer in their SPIFFE ID, and every machine route takes it from the certificate (`identity/machine/id.go`, `node/report.go`, `node/leases.go`). A join code names its customer. Runners are keyed by `customer/machine` and `steprun.Run` checks the lease's agent (`config`, `steprun`). Board pages read one customer's view. The new `sessions` and `leader` tables hold no customer data; events stay under row-level security. Subscribe's lease events leave out the repository and command (`feed/data.go`). | `TestIDAndParse`, I: `TestIntegrationJoiningAMachine` (another customer's code), `TestRunRefusesWhatItCannotRun`, `TestRunRefusesALeaseNotGranted`, `TestLeasesPage`, `TestMachinesPage`, `TestAnotherAgentGetsNoKey`, I: `TestIntegrationSubscribeKeepsEachAgentToItsCustomer`, I: `TestIntegrationRowLevelSecurity` | P1: 11 |
| T10 | **A bad plugin** | Partly | The publisher signs Ed25519 over `dispatchyard-plugin-v1`, the program's SHA-256 and the manifest; the broker checks it against the approved publisher's key at start, and the manifest's name must match the approval (`plugins/manifest.go`, `approvals.go`, `cli/plugins.go`). A plugin missing a granted need does not start; undeclared grants are not passed; secret grants must be owner-only files. The plugin runs from a copy of the checked bytes, in its own 0700 folder, with an empty environment but its socket; the broker checks the socket's peer pid and Describe against the manifest before handing over grants; stop is SIGTERM then kill after 5 s (`plugins/host.go`). **Runners:** only the caller's own granted machine lease, on the runner mapped to that customer and machine, stopped on release; argv bounded, no NUL, a program name with no leading `-`. ssh: host keys checked against the granted known_hosts with algorithms pinned, no trust on first use, each word shell-quoted, the step gated so it never runs uncapped. Kubernetes: one namespace, granted nodes only, pods with no service-account token, non-root, all capabilities dropped, RuntimeDefault seccomp, a 10-minute TTL (`plugins/kuberunner/job.go`). CI's `modules` job keeps the runner-only libraries out of the broker binary. | `TestSignAndVerify`, `TestParseManifestRefuses`, `TestLoadApprovals`, `TestGranted`, `TestRunServerRefusesAnUnsignedPlugin`, `TestValidatePlugins`, I: `TestIntegrationAPluginGetsOnlyWhatWasApproved`, I: `TestIntegrationAPluginAskingMoreThanGrantedDoesNotStart`, I: `TestIntegrationAnUnsignedPluginDoesNotStart`, I: `TestIntegrationAPluginThatSaysItIsAnotherIsStopped`, I: `TestIntegrationStopKillsAPluginThatIgnoresSIGTERM`, `TestLeaseRunOverHTTPSNeedsAToken`, `TestDialRefusesAMachineWithAnotherHostKey`, `TestHostKeyAlgorithmsAreTheGrantedKinds`, `TestRemoteCommandPassesEachWordAsItIs`, `TestRunnerPassesTheContract`, `TestRunRefusesANodeNotGranted`, `TestJobForRunsTheStepOnceOnItsNode`, I: `TestIntegrationSlackPassesTheNotifierContract`, I: `TestIntegrationSSHRunnerHoldsAStepAtItsCap` [runners], I: `TestIntegrationKubernetesRunnerRunsStepsAsJobs` [kubernetes-runner], CI `modules` | 1, 3, 4, 6, 7 |
| T11 | **A poisoned release** | Partly | `go.mod` matches the phase 2 library review (go-spiffe v2.10.0, go-systemd v22.8.0, godbus v5.2.4, x/crypto v0.61.0, client-go/api/apimachinery v0.37.4, the S3 SDK); none of the refused libraries is present. CI's `modules` job fails if the broker compiles client-go, x/crypto/ssh, go-systemd, godbus, go-plugin, openbao or minio; depguard forbids aws `config`, `processcreds` and `clientcmd`. Test images are pinned by digest. The change size (P2-26) runs `git -C DIR` with fixed arguments and hex-checked ids and is stored as the agent's claim (`sdk/go/change.go`). | CI jobs `modules`, `release-config`, `image`; `TestChangeWithoutABaseOrANumber`, `TestWithLeaseSendsTheChangeSize`, `TestReleaseTakesTheChangeSize`, `TestChangeSizes` | 4 |
| T12 | **Secrets in blocker text** (phase 2's new fields) | Yes | A lease's `repo` and `command` are masked and bounded (256 and 1024 characters); lease reasons are fixed strings; machine, account and provider names are `[A-Za-z0-9._-]`, at most 63 bytes (`lease/service.go`, `resource/check.go`). Slack gets the already-masked question, cut at 1000 runes, never the evidence; its errors carry only Slack's code. Each plugin stderr line goes to the masking logger. Step output from `/leases/v1/run` streams only to the caller, at most 64 KiB a line, and is never logged. The wrap and the key are never logged or recorded. | `TestRequestChecksAndMasksTheStep`, `TestMessage`, I: `TestIntegrationABlockerIsPostedToTheChosenChannel`, `TestLeaseRunSplitsOutputAndKeepsTheAnswerOpen`, `TestNewLoggerMasks`, `TestHandlerMasksEveryLoggedCorpusKey` | P1: 15, 20 |


## The chart with two or more brokers (P2-21)

Checked 2026-12-23 against `e1f0c31`. With `server.replicas` above 1, every broker
mounts one data volume, which the chart refuses unless it is ReadWriteMany or an
existing claim; `persistence.allowReadWriteOnceForTests` lifts that for tests on one
node only. Nothing new is shared beyond what one broker already held: the same keys
folder, checkpoint folder and Postgres log.

- **Keys made by two brokers at once:** the key store links each new key in and never
  renames over one, so when two brokers make a customer's key at the same moment one
  wins and both read the winner (`sealing/filekeystore.go`). Proved by
  `TestFileKeyStoreSharedByTwoBrokers`, which fails if the link is changed to a rename.
- **Grants and checkpoints while the leader changes (T5, T8):** only the leader sweeps,
  admits the queue and takes checkpoints, with fenced writes (P2-20). The install test
  force-deletes the leading broker's pod while 8 leases are asked for, at most 2 at once:
  each was granted and released once, never more than 2 held, a new holder and term
  took over and granted the rest (`deploy/helm/tests/takeover` [install]).
- **Agents' MCP sessions:** they live in one broker's memory, so the Service keeps each
  client on one broker (`sessionAffinity: ClientIP`); a client behind a NAT that
  changes its address, or a broker that stops, starts a new session.
- **Open:** brokers on different nodes and a real ReadWriteMany volume were not
  tested (the install test runs on one node); the volume's own access control, and
  that every broker can read every customer's wrapped keys, are as they were with one
  broker.

## Fixed since this check

- **Item 1, on Linux:** a plugin the broker starts runs in a Landlock sandbox, which
  keeps it from the broker's files. In the Helm chart each plugin runs in a container
  and as a user of its own, and the broker's container has none of its secrets
  (`docs/plugins.md`).
- **Item 3, for ports:** the sandbox lets a plugin connect only to the ports of its
  network grants, on Linux 6.7 or later. It does not bound the hosts.
- **Item 4:** each release has the four plugins, signed, with an SBOM, and
  `dispatchyard plugins sign` signs one.

## Open items

Severity is for a cluster broker that one team uses.

1. **A plugin runs as the broker's own user.** **High.** The plugin host gives each
   plugin its own folder, an empty environment and only its granted needs, but sets no
   other user, namespace or seccomp profile (`plugins/host.go`). So the grants bound
   what the broker hands a plugin, not what a plugin can read: a signed, approved
   plugin can read every file the broker can. Approve only plugins you would trust
   with the broker's own keys. Not planned yet.
2. **Any local user on a node can reach the node agent's cap socket.** **Medium.** The
   socket is open to every local user because a process can only cap itself: the
   agent caps the process the kernel names on the socket, never one a request names
   (`node/capsock.go`). Not planned yet.
3. **A plugin's network grant is recorded but not enforced.** **Medium.** The broker
   checks that a plugin's `network` need was granted, then does nothing more with it.
   The chart's NetworkPolicy (`plugins.egress`) bounds the broker's whole pod, not
   each plugin. The plugin and runner pages say so.
4. **The plugin programs are outside the release pipeline, and there is no command to
   sign a plugin.** **Medium.** `.goreleaser.yaml` and the image build only
   `dispatchyard`, so the four `cmd/dispatchyard-*` programs get no signature, SBOM,
   provenance or reproducible build, and operators build them. The broker checks
   plugin signatures, but only the tests can make one, and there is no rotation or
   revocation of a publisher's key (P5-05).
5. **A Kubernetes step runs uncapped until the node agent holds it.** **Low.** The
   Kubernetes runner sets the step's memory as a request, never a limit, since a limit
   would kill the step. The node agent holds the pod at `memory.high` once the broker
   knows the pod and the agent's next look comes round, every two seconds
   (`docs/kubernetes-nodes.md`).
6. **The Kubernetes runner's Role is broad.** **Medium.** The Role is exactly what the
   runner calls (create and delete jobs; get, list and delete pods; read pod logs),
   but whoever holds its token can run any image on any node in its namespace, bounded
   only by the namespace's Pod Security level. `docs/kubernetes-runner.md` asks for a
   namespace that holds nothing but steps and enforces the restricted level.
7. **Steps on one ssh machine share one login user.** **Low.** The ssh runner holds
   each step in its own systemd scope, but every step on that machine runs as the
   runner's login user, so one step can signal another or lift its own cap
   (`docs/ssh-runner.md`).

### Phase 1 items that phase 2 changed

- **1 (checkpoints stay on the broker's disk):** P2-19 adds copies. Checkpoints can
  be copied to an S3 bucket under object lock in compliance mode, never overwritten,
  and the broker refuses a bucket without object lock.
- **13 (who may act is not in the log):** better. Join codes (as their hash), joins
  and certificate renewals are events. The plugins file and its approvals, the
  runners, the lease policy and the vault settings are still files read at start.
- **6 (no answer-key rotation):** the answer key may now come from the vault; there is
  still one key and no rotation.
- **2 to 5, 7 to 11, 14 to 22, less what the phase 1 page marks fixed,** still
  apply.

## Not checked

- Two or more brokers on different nodes, or on a real ReadWriteMany volume.
