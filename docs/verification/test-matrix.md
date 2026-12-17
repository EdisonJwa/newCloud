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
| `go test ./... -count=1` | **PASS — 1,902 tests in 58 packages** (final, Go 1.27.3). Commit `e8b5f06`'s message says 1,869: that number was inferred before the last run and is wrong; this table is the authoritative count. |
| `go test -race ./internal/av ./internal/worker ./internal/store ./internal/dav -count=1` | PASS — 684 tests |
| `go test -race ./internal/server -count=1` | PASS — 555 tests |
| `go vet ./...` | PASS (final) |
| `gofmt -l cmd internal` | No output (final) |

A Windows CI run failed once in `TestWebDAVFavoriteIsALiveProperty` with `store: not found`. It did
not reproduce in 20 local runs, 10 race-detector runs, or a CI rerun, but inspection found a real
race in the in-memory store: `AddUser` wrote outside the transaction lock, so a commit could erase a
user seeded during the snapshot-to-commit window. `AddUser` now takes that lock, and
`TestAddUserDuringATransactionIsNotLost` fails with "lost at commit" without it. `EnsureRoot` was
tried the same way and reverted: callers invoke it from inside transactions, so it deadlocked. That
remaining seed window is untested rather than fixed; the production backend is PostgreSQL.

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

1. **~~PostgreSQL runtime~~ — CLOSED 2026-12-04.** CI run 47265235367 executed migration `0027`,
   the full conformance suite including `ContentScans`, the reset bug (SEC-019), and the
   lifecycle's atomicity/rollback/permission cases against PostgreSQL 17. Evidence quoted below.
2. **Real clamd — PARTIAL.** A real daemon detects EICAR and quarantine holds over REST, WebDAV,
   **tus**, **legacy resumable**, **drop-box**, **COPY**, **versions**, the **tree layout**, and the
   **ZIP preflight**. Not exercised live: **previews** (EICAR is not an image and there is no safe
   infected-image fixture; the pending-image gate is covered in-memory).
3. **Real object storage.** S3 backend remains fake/moto-tested only.
4. **Real Nextcloud clients.** No desktop/Android/iOS run was performed; the matrix in
   `docs/guides/nextcloud-clients.md` is protocol-level, not device-level.
5. **Browser E2E for uploads.** The web client still uses the deprecated protocol; no migration was
   performed in this pass.
6. **External-mount audit failure.** The `503` path has a server-level fault-injection test
   (`TestRemoteWriteAfterAuditFailureIsNotReportedAsSuccess`) but no live remote was used.
7. **Performance.** No benchmark of the gate's extra resolve+verdict lookup per read, nor of scan
   backlog at scale.
8. **SFTP against a real server.** The pin mismatch/TOFU paths are tested against the in-repo SSH
   server; no OpenSSH/Cisco appliance interop run was performed.

## Status dimensions

Kept separate because they answer different questions; an APPROVE in one is not evidence for
another.

| Dimension | Status (2026-12-04) | Basis |
| --- | --- | --- |
| Implementation | COMPLETE for SEC-001…022, CS-02 gate, SFTP pinning | source + tests in this tree |
| Code review | APPROVED (round 3) | independent reviewer, no blocking findings |
| Runtime verification | **VERIFIED for the paths CS-02 lists** | CI runs 47270029745 and 47298868035 (Go 1.27.4): PostgreSQL 17 + clamav/clamav:1.4, `REQUIRE_INTEGRATION=1`, structured evidence gate, zero skips |
| Integration acceptance | **PENDING** | no real desktop/mobile client run; CS-14 owns it |
| Production readiness | **NO-GO** | see below |

### CI evidence (run 47270029745, HEAD `e8b5f06`, branch `security/phase-0-content-security`)

`https://github.com/EdisonJwa/newCloud/actions/runs/47270029745` — all jobs green (`test`,
`windows`, `web`, `vulncheck`, `migration-syntax`).

Executed against real services, quoted verbatim from the `test` job log:

```
--- PASS: TestPGConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected (0.00s)
--- PASS: TestPGMigration0027UpgradesWithExistingData (0.18s)
--- PASS: TestPGScanEnqueueIsAtomicWithThePublish (0.17s)
--- PASS: TestPGAuditFailureRollsBackThePublishAndItsScan (0.05s)
--- PASS: TestPGApplicationRoleCanUseContentScans (0.03s)
--- PASS: TestLiveClamdDetectsEICAR (0.00s)
--- PASS: TestLiveClamAVQuarantinesEICARAcrossTheWritePaths (0.02s)
```

Zero `--- SKIP:` lines appear in the log; the evidence step fails on one.

The Go 1.27.4 merge (commit `34a1a39`, run `47298868035`) is green on all five jobs, and its
structured evidence step reports:

```
evidence OK: 15 required tests passed, no mandatory skips, 0 optional skips
```

Go 1.27 compatibility: before the bump, 23 golden fixtures were generated under Go 1.26.11
(audit preimages/hashes/metadata, checkpoint canonical bytes and Ed25519 signatures, ticket tokens
and MACs, upload-session records, audit export JSON/CSV, export manifest, SBOM, SHA256SUMS). They
pass unchanged under Go 1.27.4, and a sensitivity check failed at the first differing byte when one
fixture was altered. The upgrade branch's full suite and 25 golden tests pass under 1.27.4. What
this does not prove: an independent regeneration under 1.26.11 on this machine (the fixtures were
produced on the isolated branch; the record relies on that branch's log), and a container build.

The Go 1.27.5 pin (commit `8459454`, run `50034197492`, 2026-12-17) is green on all five jobs, and
the `test`, `windows`, `vulncheck` and `migration-syntax` jobs all report `go1.27.5`. It moved from
1.27.4 because `vulncheck` had begun to exit 3 on the previous tip (run `50029122034`): six
standard-library advisories reachable from this code at 1.27.4 — GO-2026-7037, 7038, 7039, 7049,
7051 and 7052 — all fixed in 1.27.5. The same tree had passed `vulncheck` on 2026-12-04 (run
`47315164836`). Its structured evidence step reports:

```
evidence OK: 16 required tests passed, no mandatory skips, 0 optional skips
```

and `vulncheck` reports "No vulnerabilities found". The 16th required test is
`TestPGConformance/Namespaces`, added with the Team Spaces merge (commit `e868b5e`). No golden
fixture changed with either commit, and the full suite that contains them is green under 1.27.5 in
that run. What this does not prove: a container build on `golang:1.27.5-bookworm`.

What this proves: migration `0027` applies to a database holding representative 0026-era data and
the second apply is a no-op; the reset bug (SEC-019) is fixed on PostgreSQL; enqueue atomicity,
audit-failure rollback and the application role's DML on `content_scans` hold there; a real ClamAV
build detects EICAR through the INSTREAM client; and the real server quarantines it over REST and
WebDAV with the verdict persisted by hash.

What it does not prove, and this record does not imply: tus and legacy resumable upload paths
against the live daemon, or the tree layout against it (both still in-memory only), and no physical
client device has connected.

## Production readiness verdict

**CONDITIONAL — NO-GO.**
Runtime verification for the CS-02 matrix is now real: PostgreSQL 17 and a live ClamAV both executed
in CI, with zero skips and raw logs quoted below. What keeps the recommendation at NO-GO is not this
change set's core claim but the remaining acceptance surface: several publish/read paths have only
in-memory coverage, no real client device has connected (CS-14), S3 is fake-tested, uploads are not
migrated to tus (CS-01), and nothing has been benchmarked. Adding these would change the product's
operational envelope, and calling them done from unit tests is exactly the substitution this
document exists to prevent.

Code review (APPROVED) and runtime verification (VERIFIED for the listed paths) are separate
dimensions; neither is a production-readiness sign-off, and this record does not present them as
one.
