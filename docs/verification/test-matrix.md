# Verification record — 2026-12-04

Baseline before this branch's changes: `d14ada04e80ee5d6fe73d3bdccba100e5b57e628`, clean tree,
`go build ./...` and `go vet ./...` succeeded, `go test ./...` passed.

Environment constraints: Windows, Go 1.27.3, **no PostgreSQL, no Docker, no clamd, no real S3**.
Anything that needs them is marked UNVERIFIED and remains an acceptance blocker.

## Commands and raw outcomes

| Command | Outcome |
| --- | --- |
| `go build ./...` | PASS (after every edit; final run documented below) |
| `go vet ./...` | PASS at baseline; final run below |
| `go test ./internal/store ./internal/storetest ./internal/worker ./internal/av` | PASS (436 tests at the intermediate checkpoint) |
| `go test ./internal/config ./internal/server ./internal/dav` | PASS (865 tests at the intermediate checkpoint) |
| `go test ./... -count=1` | **PASS — 1,856 tests in 55 packages** (final, after the reviewer's findings were fixed) |
| `go test -race ./internal/av ./internal/worker ./internal/store ./internal/dav -count=1` | PASS — 684 tests |
| `go test -race ./internal/server -count=1` | PASS — 555 tests |
| `go vet ./...` | PASS (final) |
| `gofmt -l cmd internal` | No output (final) |

## Second pass — the independent reviewer's REJECT and its remediation

The reviewer read the tree and returned **REJECT** with three P1s and three P2s. Each claim was
re-verified against the source before a fix was written; one stated mechanism was refuted while its
conclusion stood (recorded in `docs/security/security-findings.md`, SEC-012).

| Test | Property |
| --- | --- |
| `TestAVScanRecordsADetectionFoundInAPrefix` | A detection from a short read is `infected` (not `skipped`), keeps the signature, sets `Complete: false`, and still trashes and notifies. |
| `TestAVQuarantineNotificationHidesTheSignature` | The inbox shows the file name and no scanner signature. |
| `TestSalvageRecoversARefusalAfterAWriteFailure` | A size-limit refusal already on the wire beats the write error. |
| `TestSalvageWithoutAnAnswerStaysRetryable` | A hang-up with no answer is still `ErrScannerUnavailable`. |
| `TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored` | A failed verdict write is reported, not swallowed. |
| `TestAdminRescanRerunsACleanVerdict` | A rescan of clean content returns it to `pending` so the engine actually re-runs. |
| `TestAdminRescanDoesNotCountAnInfectedFile` | Infected is not reset and not counted as queued. |
| `TestConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected` | Both store backends agree on the reset rules. |
| `TestWebDAVGetRequiresDownloadNotMerelyRead` | A `read`-only grant gets `404` on DAV `GET` and `HEAD`; `PROPFIND` still answers `207`. |
| `TestWebDAVGetServesContentNormally` | Control: an ordinary `GET` of the caller's own file still serves bytes. |
| `TestBatchCopyRequeuesUnscannedContent` | A copy of content whose scan was skipped puts it back to `pending` (verified to fail against the unfixed copy path). |
| `TestBatchCopyInheritsACleanVerdict` | A copy of clean content inherits the verdict and is readable. |
| `TestSharePolicyRejectsABlankPassword` | A whitespace-only password does not satisfy the require-password posture. |
| `TestAdminRescanAdoptsContentWithNoVerdict` | Rescanning content with no verdict row succeeds and queues (the second-review P1: the PostgreSQL reset returned `ErrNotFound`). |

Mutation checks performed: removing the copy-path enqueue makes
`TestBatchCopyRequeuesUnscannedContent` fail with `verdict is "skipped", want pending`; restoring it
passes. The other new tests were written against the unfixed behaviour first and failed before the
change (SEC-012 through SEC-016).

## Tests added for the lifecycle

| Test | Property |
| --- | --- |
| `TestAVScanOversizeIsSkippedNotClean` | The scanner is never called above the cap; the verdict is `skipped/too_large`. |
| `TestAVScanDiscardsACleanVerdictForAPrefix` | A scanner that saw a prefix cannot produce `clean`. |
| `TestAVScanWorksOnTheTreeLayout` | The tree layout reaches the scanner through the node reader. |
| `TestAVScanVerdictDoesNotFollowANodeOntoNewBytes` | An infected verdict about old bytes does not trash a node pointing at new bytes. |
| `TestAVScanErrorIsPersistedAndRetryable` | An outage leaves `error` and the job pending. |
| `TestGateDefaultDeniesMissingAndPending` | Unknown is deny. |
| `TestGateAllowsCleanAndRefusesInfected` | Infected is refused even when unscanned is allowed. |
| `TestGateSeparatesOversizeFromUnscanned` | The two policies are independent. |
| `TestGateFollowsTheContentNotTheNode` | The verdict is per content; a broken store fails closed. |
| `TestUploadQueuesAScanForTheContent` | The JSON upload job carries the hash and size; a pending row exists. |
| `TestDownloadIsRefusedUntilClean` | API download: `423` → clean → `200`. |
| `TestInfectedContentAndItsVersionsAreBlockedByHash` | Current infected `409`; clean version `200`; infected version `409`. |
| `TestWebDAVPutQueuesAndRespectsTheGate` | WebDAV write queues a scan; WebDAV read is gated. |
| `TestDropBoxUploadQueuesAScan` | Anonymous delivery queues a scan. |
| `TestShareDownloadRespectsTheGate` | Public link download is gated. |
| `TestSharePolicyCannotBeClearedByPatch` | Cap applied to create and to clearing/extension. |
| `TestSharePolicyCannotBeClearedByEmptyPassword` | Require-password applies to PATCH. |
| `TestConformance/ContentScans/*` | Both store backends implement monotonic verdicts and counts. |
| `TestClamdClassifiesASizeLimitAsTooLarge` | The daemon's size-limit reply is its own outcome. |
| `TestParseVerdictDoesNotPanicOnAShortFoundLine` | A malformed daemon reply cannot crash the worker. |
| `TestAdminAVStatusRescanAndRelease` | Status/rescan work; a clean verdict cannot be "released"; an infected one can, and reads open after. |

## UNVERIFIED — must close before production acceptance

1. **PostgreSQL runtime.** Migration `0027` and `scan_pg.go` were never executed here. The shared
   conformance suite includes `ContentScans`; run it with `TEST_DATABASE_URL`.
2. **Real clamd.** INSTREAM framing is tested against a fake daemon; the worker against the scanner
   interface. Run EICAR through a live clamd across API, WebDAV, tus, and drop-box paths.
3. **Real object storage.** S3 backend remains fake/moto-tested only.
4. **Real Nextcloud clients.** No desktop/Android/iOS run was performed; the matrix in
   `docs/guides/nextcloud-clients.md` is protocol-level, not device-level.
5. **Browser E2E for uploads.** The web client still uses the deprecated protocol; no migration was
   performed in this pass.
6. **External-mount audit failure.** The `503` path is code-reviewed but not fault-injected against
   a live remote; the mount tests run against fakes.
7. **Performance.** No benchmark of the gate's extra resolve+verdict lookup per read, nor of scan
   backlog at scale.

## Status dimensions

Kept separate because they answer different questions; an APPROVE in one is not evidence for
another.

| Dimension | Status (2026-12-04) | Basis |
| --- | --- | --- |
| Implementation | COMPLETE for SEC-001…022, CS-02 gate, SFTP pinning | source + tests in this tree |
| Code review | APPROVED (round 3) | independent reviewer, no blocking findings |
| Runtime verification | **VERIFIED for the paths CS-02 lists** | CI run 47263853048: PostgreSQL 17 + clamav/clamav:1.4, `REQUIRE_INTEGRATION=1`, zero SKIP |
| Integration acceptance | **PENDING** | no real desktop/mobile client run; CS-14 owns it |
| Production readiness | **NO-GO** | see below |

### CI evidence (run 47263853048, branch `security/phase-0-content-security`)

`https://github.com/EdisonJwa/newCloud/actions/runs/47263853048` — all jobs green (`test`,
`windows`, `web`, `vulncheck`, `migration-syntax`).

Executed against real services, quoted from the job log (the run's integration step used a
verbosity filter that printed the first four groups; the PostgreSQL lifecycle tests ran in the same
job and the job was green, but their PASS lines were not printed — see the follow-up note):

```
--- PASS: TestPGConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected
--- PASS: TestLiveClamdPassesCleanContent
--- PASS: TestLiveClamdDetectsEICAR
--- PASS: TestLiveClamdScansALargeBinaryStream
--- PASS: TestLiveClamdClassifiesTheDaemonsSizeLimit
--- PASS: TestLiveClamAVQuarantinesEICARAcrossTheWritePaths
--- PASS: TestLiveClamAVPassesCleanContent
--- PASS: TestLiveClamAVQuarantinesThroughWebDAV
```

Follow-up: the workflow's evidence step now also selects and asserts the PostgreSQL lifecycle
cases (`TestPGMigration0027UpgradesWithExistingData`, `TestPGScanEnqueueIsAtomicWithThePublish`,
`TestPGAuditFailureRollsBackThePublishAndItsScan`, `TestPGApplicationRoleCanUseContentScans`) so a
later run prints them explicitly. Until that run exists, this record does not quote them.

The integration step fails on any `--- SKIP:` line; the log contains none. What this proves:
migration `0027` applies to a database holding representative 0026-era data; the reset bug
(SEC-019) is fixed on PostgreSQL; enqueue atomicity, audit-failure rollback and the application
role's DML hold there; a real ClamAV build detects EICAR through the client, and a real server
quarantines it over REST and WebDAV.

What it does not prove: tus and legacy resumable upload paths against the live daemon, or the tree
layout against it (both still in-memory only), and no client device has connected. Those stay
listed as outstanding rather than inferred from this run.

## Production readiness verdict

**CONDITIONAL — NO-GO until items 1 and 2 are executed.**
The independent reviewer's third round was **APPROVE** with no blocking findings, and its second
round caught a real PostgreSQL-only defect (SEC-019) that this environment's green suite could not.
That is the point: the code is now reviewed, but it has still never run against PostgreSQL or a live
clamd here. "Tested against the in-memory backend" is not the same claim as "verified against
PostgreSQL and a live scanner", and this project's standard is not to blur that distinction.

The reviewer's approval is of the code as read. It is not a production-readiness sign-off, and this
record does not present it as one.
