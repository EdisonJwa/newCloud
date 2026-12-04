# ADR-0018: Content-security verdicts keyed by content hash

- **Status:** Proposed — implementation complete; code review APPROVED (round 5, 2026-12-04);
  runtime verification VERIFIED for the CS-02 paths (CI run 47271946948: PostgreSQL 17 + real
  clamd, zero mandatory skips); integration acceptance PENDING; production readiness NO-GO.
  The decision is not accepted as production-ready while the remaining live paths, real clients
  and the tree-layout binding (SEC-023) are outstanding (`docs/verification/test-matrix.md`).
- **Date:** 2026-12-04
- **Supersedes:** the implicit "asynchronous scan with no read gate" design in the M5 note
- **Related:** ADR-0003 (storage layouts), ADR-0004 (metadata store), ADR-0013 (operation consistency)

## Context

The first antivirus implementation scanned asynchronously and stored nothing. Three consequences
were observable in the source:

1. `io.LimitReader` sent a prefix of an oversized file to clamd and treated `stream: OK` as a pass
   for the whole file.
2. The tree layout had no hash-addressed reader, so its jobs logged a warning and completed.
3. The job named a node id, so a concurrent overwrite could be judged by an old revision's scan —
   and a clean verdict could not be reused because it was never written down.

No read path consulted a verdict, so a file was readable from the moment it was published until
(and unless) a scan detected something.

The product claim is audit-first and honest-failure. "Scanned" has to mean something a reader can
rely on, and an unknown state cannot be served as clean.

## Decision

1. **The verdict belongs to the bytes.** `content_scans` is keyed by SHA-256, which every layout
   computes on write. The job payload carries `sha256` and `size`; the worker re-hashes the stream
   it sent and refuses to record `clean` unless the byte count and digest match.
2. **`clean` means the whole file.** `complete` is stored separately and the schema refuses
   `state='clean' AND NOT complete`. Files above `antivirus.max_scan_bytes` are recorded as
   `skipped`/`too_large`; the scanner is not called. clamd's `INSTREAM size limit exceeded` reply
   is the same outcome, never "clean".
3. **Every local read path asks the gate.** API download, content origin, share download, both
   thumbnail routes, shared content, version content, ZIP preflight, WebDAV `GET`, and
   content-search hits. The gate is `av.Gate`; missing/pending/error/skipped is `423`, infected is
   `409`, and the answer is derived from the content address rather than the node.
4. **Every local write path enqueues inside its transaction.** `av.EnqueueScan` is called by
   `publishFile` (simple, chunked, tus), WebDAV `PUT` (create and update), and the public drop-box
   upload. A publish cannot commit without its pending row and job.
5. **Verdicts are monotonic.** `infected` cannot be replaced by anything except an explicit
   administrator release; `clean` cannot be downgraded to pending/error/skipped. Both store
   backends enforce the same rules, and the shared conformance suite exercises them.
6. **Quarantine is a verdict first, a trash second.** Infected content is blocked for every
   reference — other nodes, versions, deduplicated owners — by the hash verdict. The triggering
   node is also trashed and its owner notified for UX; restoring from the trash does not make the
   bytes readable.
7. **The posture is explicit.** `unscanned_access` and `oversize_access` default to `deny` when
   scanning is enabled. `allow` exists for operators who choose availability, and the choice is
   logged and reported by `GET /api/admin/av`.
8. **Administrators can re-drive and correct.** `POST /api/admin/av/rescan` (one node, or paged),
   `POST /api/admin/av/release` (false positive, requires the SHA-256 and a reason, audited).
   A rescan resets the verdict to `pending` first (`ScanTx.ResetBlobScan`), because a clean verdict
   is monotonic and an overwrite of `pending` would be dropped — which made the endpoint a silent
   no-op on content the engine had already passed. It refuses `infected`: that needs the release
   operation, with its reason and audit row.
9. **A detection is recorded even when the read was short.** The scanner reads through a
   hash-bound reader, so a short count means the stream ended early and the signature was found in
   a genuine prefix of the addressed content. Such a verdict is stored `infected` with
   `complete=false` and the quarantine consequences still run. The alternative — treating it as a
   skip — handed the file to `unscanned_access: allow` as a pass. A detection whose bytes hash to
   something *other* than the target is still discarded: those are different content.
10. **The signature is operator information, not user information.** The quarantine notification
    carries the file name only; the audit row carries the signature. An uploader can read their own
    inbox, and a signature name tells them which engine version caught what.

## Alternatives considered

- **Synchronous scan on the write path** (Nextcloud's inline wrapper). Rejected: it makes every
  upload wait on a daemon and turns a clamd outage into an upload outage, contrary to the
  single-binary availability posture. The pending-state gate provides the same read guarantee
  without coupling write availability to the scanner.
- **A boolean `scanned` on the node.** Rejected: it cannot distinguish clean, infected, pending,
  skipped, and error, and a node id is mutable.
- **A per-upload event with no verdict cache** (oCIS). Rejected: deduplicated content would be
  scanned repeatedly and a version would lose its verdict.
- **Fail-open when no verdict exists.** Rejected as the default: it is the defect being fixed.
  Available only as an explicit configuration choice.
- **A separate quarantine store in this ADR.** Deferred. The read guarantee does not depend on it;
  the remaining gap is forensic export and admin-only purge, tracked as CS-03.

## Consequences

- One extra metadata resolve plus one verdict lookup per content read when scanning is enabled.
  Both are indexed reads; not benchmarked at scale yet.
- Enabling scanning on an existing deployment leaves prior content without a verdict; the default
  posture denies it until rescanned. The admin rescan endpoint pages through it.
- A ClamAV signature update does not invalidate existing `clean` verdicts. CS-04 adds an engine
  epoch and a re-evaluation sweep.
- External mounts, the export CLI, and the restore drill read bytes outside this lifecycle. Their
  guarantees are stated separately; the mount API must not imply parity.
- The migration is additive (`0027`), with no destructive change to existing tables.

## Evidence

Regression tests (all passing in the final run): `TestAVScanOversizeIsSkippedNotClean`,
`TestAVScanDiscardsACleanVerdictForAPrefix`, `TestAVScanWorksOnTheTreeLayout`,
`TestAVScanVerdictDoesNotFollowANodeOntoNewBytes`, `TestGateFollowsTheContentNotTheNode`,
`TestDownloadIsRefusedUntilClean`, `TestInfectedContentAndItsVersionsAreBlockedByHash`,
`TestWebDAVPutQueuesAndRespectsTheGate`, `TestDropBoxUploadQueuesAScan`,
`TestShareDownloadRespectsTheGate`, `TestConformance/ContentScans/*`.

Added after the independent review:

| Test | Property |
| --- | --- |
| `TestAVScanRecordsADetectionFoundInAPrefix` | Decision 9: a detection from a short read is `infected`, not a skip. |
| `TestAVQuarantineNotificationHidesTheSignature` | Decision 10. |
| `TestSalvageRecoversARefusalAfterAWriteFailure` | Decision 2's mid-stream half: a refusal already on the wire beats the write error. |
| `TestSalvageWithoutAnAnswerStaysRetryable` | The same fix does not turn a silent hang-up into a verdict. |
| `TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored` | Decision 1: a lost verdict write fails the job. |
| `TestAdminRescanRerunsACleanVerdict` | Decision 8's reset semantics. |
| `TestAdminRescanDoesNotCountAnInfectedFile` | Decision 8's refusal. |
| `TestConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected` | Both backends agree. |
| `TestBatchCopyRequeuesUnscannedContent` | Decision 4 extended to COPY: a copy re-queues content with no live verdict. |
| `TestWebDAVGetRequiresDownloadNotMerelyRead` | Decision 3 applied to the WebDAV byte route. |

Outstanding verification: PostgreSQL execution of migration `0027` and `scan_pg.go`, and a live
clamd/EICAR run. Both are release blockers; see `docs/verification/test-matrix.md`.
