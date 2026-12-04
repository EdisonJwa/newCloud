# Security findings — Phase 0 audit, 2026-12-04

Baseline: `d14ada04e80ee5d6fe73d3bdccba100e5b57e628` plus the changes on this branch.
Every finding below was reproduced against the source at that commit (or refuted). Line
references name the function because line numbers move.

Status vocabulary: **FIXED** (code + regression test), **PARTIAL** (the exploitable half is closed,
a weaker guarantee remains and is stated), **OPEN**, **REFUTED**.

## Summary

| ID | Severity | Finding | Status |
| --- | --- | --- | --- |
| SEC-001 | High | An oversized file was scanned only up to `max_scan_bytes`; a `stream: OK` for the prefix was treated as a clean verdict for the whole file (`worker/av.go`, `io.LimitReader`). | FIXED |
| SEC-002 | High | A file was readable while its scan was pending, failed, or never queued; no verdict was persisted anywhere. | FIXED |
| SEC-003 | High | The `tree` layout logged "no content reader" and completed every scan as if it had run. | FIXED |
| SEC-004 | High | A scan job named only a node id. A concurrent overwrite could be quarantined for the previous revision's signature, and a clean result was never recorded. | FIXED |
| SEC-005 | High | WebDAV `PUT` and public drop-box uploads published bytes with no scan job. | FIXED |
| SEC-006 | Medium | "Quarantine" was a move to the user's trash, which the user controls. | PARTIAL — the verdict now blocks the bytes independently of the trash; there is still no separate forensic namespace. |
| SEC-007 | Medium | Under a max-expiry sharing policy, `PATCH expires_in_seconds <= 0` removed the expiry, making a capped share permanent. Creating with no expiry also bypassed the cap. | FIXED |
| SEC-008 | Medium | Under a require-password policy, `PATCH password: ""` attempted to remove the password (and answered `500`). | FIXED |
| SEC-009 | Medium | WebDAV `GET`/`HEAD` required only `read`, not `download`, so a "metadata only" grant could take the bytes. | FIXED |
| SEC-010 | Medium | External-mount writes reported success after the audit append failed; the error was discarded with `_ =`. | PARTIAL — the response is now `503 audit_unavailable_after_remote_write`; there is no durable intent journal, so the remote change is still not transactionally recorded. Regression: `TestRemoteWriteAfterAuditFailureIsNotReportedAsSuccess` (verified to fail against the unfixed handler). |
| SEC-011 | Low | Content-search hits were returned for quarantined/pending bytes, disclosing that a blocked document contains the query. | FIXED at query time; the indexer still extracts text before a verdict (see OPEN-3). Regression: `TestASearchHitIsDroppedUntilItsContentIsClean`. |
| SEC-012 | High | A detection found before the reader ended (short stream) was converted into `skipped`/`incomplete` and the job completed. Under `unscanned_access: allow` the file was then served; under `deny` it was blocked but never isolated as infected. Found by the independent reviewer. | FIXED |
| SEC-013 | Medium | The quarantine notification stored the ClamAV signature in `meta`, and the notifications API returns `meta` verbatim. The uploader could read the exact detection name. Found by the independent reviewer. | FIXED |
| SEC-014 | Low | A mid-stream `INSTREAM size limit exceeded` refusal (daemon answers and closes while the client is still writing) became `ErrScannerUnavailable`, so the job retried forever instead of recording `skipped`/`too_large`. Found by the independent reviewer. | FIXED |
| SEC-015 | Low | `markSkipped`/`markError` discarded their store error; a job completed successfully even when its verdict row was never written. Found by the independent reviewer. | FIXED |
| SEC-016 | Low | `POST /api/admin/av/rescan` was a silent no-op on content whose verdict was already `clean` (monotonicity rejected the `pending` write) and still reported it as queued; infected was counted as queued though it cannot be reset. Found by the independent reviewer. | FIXED |
| SEC-017 | Low | Server-side COPY (JSON batch and WebDAV) published a new node with no scan job. Same-hash copies inherit the verdict, but content with no verdict stayed unscanned forever under `unscanned_access: allow`. Found by the independent reviewer. | FIXED |
| SEC-018 | Low | The require-password policy accepted a whitespace-only password on share creation. Found during remediation of SEC-007/008. | FIXED |
| SEC-019 | High | `ResetBlobScan` on PostgreSQL returned `ErrNotFound` for a hash with no verdict row, while the in-memory backend and the conformance suite require `(false, nil)`. Admin rescan of content uploaded before scanning was enabled — the case the endpoint exists for — answered 404 and queued nothing. Found by the independent reviewer on the second pass; the PostgreSQL half of the conformance suite does not run in this environment. | FIXED |
| SEC-020 | High | The SFTP client used `ssh.InsecureIgnoreHostKey()`: any host answering on a mount's address received its username and password and could serve arbitrary bytes. Key exchange protects the channel, not the far end's identity. Found by the Project Owner review (P0 4.1). | FIXED |
| SEC-021 | High | A known infection became readable when `antivirus.enabled` was false: the gate short-circuited on `!Policy.Enabled` and was not even wired. Disabling the scanner must stop new verdicts, not erase existing ones. Found by the P0 4.2 invariant investigation. | FIXED |
| SEC-022 | High | Read-gate versus content-open race: the gate checked the node's content address, then the read path opened **by path** and the content store re-resolved it. An overwrite in between served a new, unscanned revision under the old verdict. Found by the P0 4.2 invariant investigation. | FIXED for the blob layout and for every read surface; the tree layout has a residual window (SEC-023). |
| SEC-023 | High (tree layout only) | The tree layout is path-addressed, so opening gives no proof that the handle is the address whose verdict was checked. A physical-first publish (rename new bytes, then commit metadata) is served under the old verdict; the post-open metadata recheck sees the still-old address and passes. ADR-0013's publication fence (`internal/fence` + `consistency.OpenLive`) is implemented but wired to **no production call site**, so it protects nothing today. Found by the P0 4.2 tree-binding investigation. | OPEN — fix is to wire the fence; tree profile is not production-ready for this class. |
| SEC-024 | Medium | Content-search body hits required only an authorization, not `download`. A caller granted metadata visibility but not download received a hit — plus the content SHA-256 — which is content access, not metadata. Found by the Project Owner-directed security-scope review. | FIXED |
| SEC-025 | Medium | SFTP trust-on-first-use capture was read-then-write: two concurrent first connections could both observe an empty pin and the second could overwrite the first's, so an impostor on one connection could replace the established pin. Found by the same review. | FIXED — `PinMountHostKey` is a compare-and-set; a conflicting pin refuses the dial. |

## Evidence and fixes

### SEC-001 — truncated scan reported clean

`internal/worker/av.go` passed `io.LimitReader(rc, limit)` to the scanner. clamd answered
`stream: OK` for the prefix; the worker returned success without recording anything. The config
comment at `internal/config/config.go` claimed oversize files were "NOT scanned", which the code
did not do.

Fix: the size is checked before opening the stream. Above `max_scan_bytes` the verdict is
`skipped`/`too_large` and the scanner is not called. `clamd`'s own `INSTREAM size limit exceeded`
reply is now `av.ErrStreamTooLarge`, not `ErrScannerUnavailable`, and is also recorded as skipped.
Regression: `TestAVScanOversizeIsSkippedNotClean`, `TestClamdClassifiesASizeLimitAsTooLarge`.

### SEC-002 — no pending-state read gate

No table or column stored a verdict; every read path opened bytes unconditionally.

Fix: migration `0027_content_scans.sql`, `store.ScanRecord`/`ScanTx`, `av.Gate`. The gate is
consulted by the API download, the content origin, both share download routes, both thumbnail
routes, version content, ZIP preflight, WebDAV `GET`, and content-search hits. Default posture is
deny; `423` for pending/skipped, `409` for infected. Regression:
`TestDownloadIsRefusedUntilClean`, `TestGateDefaultDeniesMissingAndPending`,
`TestShareDownloadRespectsTheGate`.

### SEC-003 — tree layout unscanned

`scanNode` only had a hash-addressed reader, which the tree layout does not have.

Fix: `worker.NodeContent` + `server.ContentReader.OpenNode`, wired in `main.go`. The tree layout
now scans through the same path resolution its indexer uses. Regression:
`TestAVScanWorksOnTheTreeLayout`.

### SEC-004 — verdict followed a mutable node

The job payload was `{"node_id": …}` and the clean path wrote nothing, so a verdict could be
applied to whatever bytes the node pointed at when the job ran.

Fix: the payload carries `sha256` and `size`, the verdict is stored by SHA-256, the worker re-hashes
what the scanner consumed and refuses to record a pass unless the byte count and digest match, and
quarantine re-reads the node under the transaction and trashes it only if it still points at the
scanned hash. Regression: `TestAVScanVerdictDoesNotFollowANodeOntoNewBytes`,
`TestAVScanDiscardsACleanVerdictForAPrefix`, `TestInfectedContentAndItsVersionsAreBlockedByHash`.

### SEC-005 — unqueued write paths

`av.scan` was enqueued only from `publishFile` (JSON simple upload, chunked complete, tus finalize).
WebDAV `PUT` (`internal/dav/resource.go`) and the public drop-box upload
(`internal/server/sharepages.go`) created nodes with no job.

Fix: `av.EnqueueScan` is called inside the metadata transaction at both sites, and from
`publishFile`. Regression: `TestWebDAVPutQueuesAndRespectsTheGate`, `TestDropBoxUploadQueuesAScan`,
`TestUploadQueuesAScanForTheContent`.

### SEC-006 — quarantine is not a namespace

The infected node is still moved to the owner's trash, which is user-controlled. The security
property no longer depends on that: the hash verdict blocks every reference (other nodes, versions,
deduplicated owners), so restoring from the trash does not make the bytes readable
(`TestGateFollowsTheContentNotTheNode`). What is still missing is a forensic copy and an
administrator-only purge path; infected bytes remain in the content store.

### SEC-007 / SEC-008 — sharing-policy bypasses

`handleShareUpdate` applied the cap only to positive durations and allowed zero/negative to clear
the expiry; it never consulted the require-password policy. Creation with no expiry also left a
share permanent under a max-expiry policy.

Fix: under `max_expiry`, creation without a duration takes the cap (or the shorter default), a
PATCH cannot clear the expiry, and a PATCH cannot clear a required password (drop boxes stay
exempt because they cannot read). Regression: `TestSharePolicyCannotBeClearedByPatch`,
`TestSharePolicyCannotBeClearedByEmptyPassword`.

### SEC-009 — WebDAV GET widened a metadata grant

`handleGet` checked `PermRead`; every other byte route checks `PermDownload`.

Fix: `handleGet` requires `PermDownload`. Metadata stays available through `PROPFIND`. The DAV
suite (229 tests) still passes.

### SEC-010 — audit failure after a remote write

`auditExternal` discarded its error on both surfaces. The remote operation cannot be rolled back,
but reporting `201`/`204` claims a recorded change that does not exist.

Fix: write call sites now use `auditExternalWrite`, which logs the mount and path, answers `503`
(`audit_unavailable_after_remote_write` / `audit-unavailable-after-remote-write`), and does not
claim success. A durable intent journal with idempotent replay remains OPEN (see backlog).

## Findings from the independent review (2026-12-04)

The reviewer was given the source and told to find blocking defects. Its verdict was **REJECT**
with three P1 items, which are recorded here as SEC-012/013/014 plus two P2s (SEC-015/016). Each
claim was re-checked against the source before being accepted; where the reviewer's stated
mechanism was wrong, the correction is recorded too, because a finding that is right for the
wrong reason still needs the right fix.

### SEC-012 — a detection on a short read was discarded

`scanNode` evaluated `!complete || !matches` **before** the infected branch, so a scanner that named
a signature and then stopped early produced `skipped`/`incomplete`. The node was not trashed, no
audit row was written, and under `unscanned_access: allow` the gate served those bytes (a skip is
not `too_large`, so `AllowHash` returns nil). The verifier's variant — an engine that matches before
EOF — reaches the same code with a genuine prefix of the addressed content.

Fix: a detection from an **incomplete** read is recorded as `infected` with `Complete: false`, the
quarantine consequences still run, and the reason is logged. A detection whose bytes hash to
something other than the target is still discarded: those are different content entirely, and
quarantining `target` for them would block innocent data. Regression:
`TestAVScanRecordsADetectionFoundInAPrefix` (asserts infected, signature kept, `Complete` false,
node trashed, owner notified).

**Correction to the reviewer's premise:** it stated clamd closes the socket on a positive detection,
so the client's next write fails. Upstream `clamd/server-th.c handle_stream` buffers every chunk into
a temporary fd and dispatches `INSTREAMSCAN` only after the zero-length terminator, so this cannot
happen. The `StreamMaxLength` refusal *is* mid-stream, and that is SEC-014.

### SEC-013 — the uploader learned the signature

`worker/av.go` put `"signature": sig` into the `av.quarantined` notification, and
`handleNotifications` returns `Meta` unchanged. Download and WebDAV responses deliberately carry
generic text; the inbox undid that, and a signature name tells an attacker which engine version
detected what.

Fix: the notification carries only the file name. The audit row keeps the signature, because the
auditor is the role entitled to it. Regression:
`TestAVQuarantineNotificationHidesTheSignature`.

### SEC-014 — a mid-stream refusal was retried forever

When a chunk would cross `StreamMaxLength`, clamd calls `conn_reply_error(... "INSTREAM size limit
exceeded.")` and closes. The client's next write fails, and the old `Scan` returned
`ErrScannerUnavailable` without reading the answer already on the wire — so the worker marked
`error`, backed off and retried content that can never be scanned.

Fix: a write failure now reads one answer line (`salvage`) before deciding. A definite answer wins;
anything else stays `ErrScannerUnavailable`. Failures while reading the *source* are not salvaged,
because the daemon is still waiting and there is no answer to find. Regression:
`TestSalvageRecoversARefusalAfterAWriteFailure`, `TestSalvageWithoutAnAnswerStaysRetryable`.

### SEC-015 / SEC-016 — silent successes in the scan bookkeeping

`markSkipped`/`markError` dropped their store error, so a lost verdict write still completed the
job. And `handleAdminAVRescan` wrote `pending` over `clean`, monotonicity dropped it, the job settled
on the old verdict, and the response still counted the file as queued — a signature-database update
could never be applied.

Fix: both helpers return the error and every call site propagates it. `ScanTx.ResetBlobScan` is the
explicit administrative reset; it refuses `infected` with `store.ErrScanInfected` (release is the
way through), and the rescan handler counts only what it actually queued. Regression:
`TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored`,
`TestAdminRescanRerunsACleanVerdict`, `TestAdminRescanDoesNotCountAnInfectedFile`, and the shared
conformance case `ResetReturnsCleanToPendingAndRefusesInfected` (both store backends).

### SEC-017 / SEC-018 — copy paths and a blank password

A server-side copy is a publish: it writes new bytes and a new node. Both COPY implementations
(`internal/server/transfer.go` batch copy, `internal/dav/move.go` for the single-file and recursive
shapes) created the node without an `av.scan` job. Because the gate is keyed by hash, copying
already-judged content is safe without one; the gap was content with no live verdict — uploaded
before scanning was enabled, or a scan that was skipped — which stayed unscanned indefinitely and
was served under `unscanned_access: allow`. Fix: an `av.EnqueueScan` inside the creating
transaction at all three sites. It is deduped by hash, so the ordinary case collapses.
Regression: `TestBatchCopyRequeuesUnscannedContent` (verified to fail against the unfixed code),
`TestBatchCopyInheritsACleanVerdict`.

Separately, the require-password policy checked `body.Password == ""`, which a password of spaces
satisfies while adding no secrecy. Fix: compare `strings.TrimSpace(...)` on creation, matching the
PATCH path. Regression: `TestSharePolicyRejectsABlankPassword`.

## Second review round (2026-12-04)

The reviewer re-read the tree. It confirmed all three original P1s fixed and agreed that the clamd
early-close premise from the first round was wrong, then found one new blocking defect — which is
the one below and the best evidence in this record that the review is doing real work: it is a
backend-parity bug that every test in this environment passes and that a PostgreSQL run would have
caught.

### SEC-019 — the PostgreSQL reset diverged from the contract on a missing row

`ScanTx.ResetBlobScan` is documented (and pinned by the shared conformance case
`ResetReturnsCleanToPendingAndRefusesInfected`) as returning `(false, nil)` for a hash with no row.
The memory backend did. `scan_pg.go` propagated `BlobScan`'s `ErrNotFound` instead, so
`enqueueForNode` returned it, the transaction rolled back, and `writeStoreError` answered 404 — for
content that has no verdict precisely because it predates scanning. A page rescan containing one
such file failed wholesale.

Fix: `scan_pg.go` treats `ErrNotFound` from the follow-up read as `(false, nil)`; `infected` still
returns `ErrScanInfected`. `enqueueForNode` additionally tolerates `ErrNotFound` as defense in
depth, with a comment saying the contract is still the contract — the caller refuses to turn a
backend divergence into a failed operation. Regression:
`TestAdminRescanAdoptsContentWithNoVerdict` (handler level), and `internal/store/pg_test.go` runs
the same conformance suite against PostgreSQL, so SEC-019 is caught whenever `TEST_DATABASE_URL` is
set.

The branch's premise was checked against the driver rather than assumed: pgx v5.11.0
`rows.go:129-134` returns `ErrNoRows` when `rows.Next()` is false, and a `RETURNING` UPDATE that
matched no rows yields no rows. Without that, the whole `pgx.ErrNoRows` branch would be dead code.

Also fixed on this round: the PATCH share route still compared the password to `""` without
trimming (SEC-018's second half), so a whitespace replacement satisfied a require-password policy.
`TestSharePolicyCannotBeClearedByEmptyPassword` now asserts the PATCH refusal too.

The reviewer's remaining P2 was accepted rather than fixed, with reasoning: a partial infected
verdict is recorded against `target` even when the bytes read do not hash to it. Requiring a hash
match would undo the prefix-detection fix (a prefix never hashes to the full digest), and the
failure mode is fail-closed — an old address marked infected that stays infected. Sticky
quarantine is the safe direction.

## P0 remediation and invariant investigation (2026-12-04, Project Owner directive)

### SEC-020 — SFTP accepted any host key

`internal/external/sftp.go` passed `ssh.InsecureIgnoreHostKey()`. The mount's username and password
therefore went to whatever answered on the endpoint's address, and the "remote" could return arbitrary
bytes that the server then served under its own authorization. Hybrid or strong key exchange does not
compensate: it protects the channel to an unauthenticated party.

Fix: `migrations/0028_mount_host_key.sql` adds `mounts.host_key` (an OpenSSH `SHA256:...`
fingerprint). `external.DialOptions` carries the pin and an optional TOFU capture callback;
`DialSFTP` builds an `ssh.HostKeyCallback` that compares fingerprints in constant time and returns
`ErrHostKeyMismatch` on a mismatch and `ErrHostKeyRequired` when unpinned under the default policy.
`mounts.sftp_trust_on_first_use` defaults to **false**; the explicit opt-in records the first
connection's key and audits `mount.host_key.trusted`. Rotation is
`PUT /api/mounts/{id}/host-key` (administrator-only, audited with old and new fingerprints and the
reason). Regressions: `TestSFTPRefusesAMismatchedHostKey`, `TestSFTPRefusesAnUnpinnedMount`,
`TestSFTPTrustOnFirstUseCapturesTheKey`, `TestMountHostKeyRotationIsAdminOnly`,
`TestSFTPMountWithoutAHostKeyIsRefused`; the pin persists on both store backends
(`TestConformance/Mounts`).

Residual: existing unpinned mounts are refused after upgrade until an operator pins them or opts
into TOFU; that is the intended secure default and is documented in
`docs/guides/configuration.md`.

### SEC-021 / SEC-022 — two lifecycle invariants that did not hold

Both came from the P0 4.2 hypothesis list and were confirmed by reading the source, not assumed:

1. **A detection stopped blocking when scanning was disabled.** `Gate.AllowHash` returned nil
   whenever `Policy.Enabled` was false, and `main.go` only constructed a gate when
   `antivirus.enabled` was true. Turning the scanner off un-quarantined every known-infected byte.
   Fix: the gate is always wired; a recorded `infected` is refused **before** the posture is
   consulted. Unscanned content still follows the configured policy, so "no scanner, no wait"
   remains true for content nobody judged. Regression:
   `TestGateStillBlocksAKnownInfectionWhenScanningIsDisabled`.

2. **The gate checked one address and the open could deliver another.** Every read path called
   `Gate.AllowNode` (which resolves the node's current blob hash) and then opened by *path*, which
   the content store re-resolved. An overwrite in the window served a new, unscanned revision under
   the old verdict. Fix: `openGatedContent` resolves the address once, gates it, and opens that
   address; `blobstore.Open` honours an explicit `Hash` as the identity while a path-only open still
   follows the path. The tree layout has no addressable version, so after opening it re-reads the
   node's address and closes the handle (answering `423`) if it changed.

   The first version of this fix covered the server's byte routes but **not WebDAV GET**, which the
   independent reviewer caught in round 4 — the same defect on the sync surface. The logic now lives
   in `internal/contentgate`, imported by both the server and the DAV handler, so the two cannot
   drift. Applied to API download, content origin, shared content, share download, both thumbnail
   routes, ZIP and WebDAV GET/HEAD/Range. Regressions:
   `TestOpenWithAnExplicitAddressServesThatAddress`, `TestOpenPassesTheGatedAddressToTheLayout`,
   `TestWebDAVGETBindsTheOpenToTheGatedAddress` (both verified to fail with the address binding
   removed), plus the existing content-missing and AV lifecycle suites.

Hypotheses investigated and found already sound: hash-bound scanning (the scanner re-hashes what it
consumed; `clean` requires count + digest), monotonic verdicts across both backends, stale-job
overwrite (an `infected` cannot be replaced; a late clean cannot erase it), release versus rescan
(reset refuses `infected`), impersonation via deduplication (a verdict is about bytes, and identical
bytes have identical verdicts by construction), and pre-existing unscanned content (denied by
default, adopted by admin rescan). Not solved here and listed as CS-04: engine/signature epochs, so a
signature update still does not automatically re-evaluate clean content.

## Traceability: finding → implementation → regression test

Every row was checked by grepping the cited symbol and running the cited test in the final suite.
No finding is closed on the strength of a configuration key or an API existing.

| Finding | Implementation | Regression test(s) |
| --- | --- | --- |
| SEC-001 | `internal/worker/av.go` (size pre-check), `internal/av/clamd.go` (`ErrStreamTooLarge`) | `TestAVScanOversizeIsSkippedNotClean`, `TestClamdClassifiesASizeLimitAsTooLarge` |
| SEC-002 | `migrations/0027_content_scans.sql`, `internal/store/scan*.go`, `internal/av/gate.go`, every read route | `TestDownloadIsRefusedUntilClean`, `TestGateDefaultDeniesMissingAndPending`, `TestShareDownloadRespectsTheGate`, `TestGateSeparatesOversizeFromUnscanned` |
| SEC-003 | `worker/av.go` (`NodeContent`), `server/contentreader.go` (`OpenNode`), `cmd/newcloud/main.go` wiring | `TestAVScanWorksOnTheTreeLayout` |
| SEC-004 | `worker/av.go` (hash+size payload, re-hash, transactional re-check before trash) | `TestAVScanVerdictDoesNotFollowANodeOntoNewBytes`, `TestAVScanDiscardsACleanVerdictForAPrefix`, `TestInfectedContentAndItsVersionsAreBlockedByHash` |
| SEC-005 | `server/files.go` `publishFile`, `dav/resource.go` `handlePut`, `server/sharepages.go` drop-box | `TestUploadQueuesAScanForTheContent`, `TestWebDAVPutQueuesAndRespectsTheGate`, `TestDropBoxUploadQueuesAScan` |
| SEC-006 | `store.ScanInfected` blocks every reference; trash is presentation only | `TestGateFollowsTheContentNotTheNode` (PARTIAL: no separate quarantine namespace, CS-03) |
| SEC-007 | `server/shares.go` create clamp and PATCH expiry switch | `TestSharePolicyCannotBeClearedByPatch` |
| SEC-008 | `server/shares.go` password policy (create + PATCH, trimmed) | `TestSharePolicyCannotBeClearedByEmptyPassword`, `TestSharePolicyRejectsABlankPassword` |
| SEC-009 | `dav/resource.go` `handleGet` requires `PermDownload` | `TestWebDAVGetRequiresDownloadNotMerelyRead`, `TestWebDAVGetServesContentNormally` |
| SEC-010 | `server/externalops.go`, `dav/external.go` (`auditExternalWrite` → 503) | `TestRemoteWriteAfterAuditFailureIsNotReportedAsSuccess` (PARTIAL: no durable intent journal, CS-09) |
| SEC-011 | `server/contentsearch.go` per-hit gate | `TestASearchHitIsDroppedUntilItsContentIsClean` (indexing-before-verdict stays open, CS-10) |
| SEC-012 | `worker/av.go` (`partialDetection`) | `TestAVScanRecordsADetectionFoundInAPrefix` |
| SEC-013 | `worker/av.go` notification meta (name only) | `TestAVQuarantineNotificationHidesTheSignature` |
| SEC-014 | `internal/av/clamd.go` (`streamChunks`, `salvage`) | `TestSalvageRecoversARefusalAfterAWriteFailure`, `TestSalvageWithoutAnAnswerStaysRetryable` |
| SEC-015 | `worker/av.go` (`markSkipped`/`markError` return errors) | `TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored` |
| SEC-016 | `store.ScanTx.ResetBlobScan`, `server/admin_av.go` | `TestAdminRescanRerunsACleanVerdict`, `TestAdminRescanDoesNotCountAnInfectedFile`, `TestConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected` |
| SEC-017 | `server/transfer.go`, `dav/move.go` COPY enqueue | `TestBatchCopyRequeuesUnscannedContent`, `TestBatchCopyInheritsACleanVerdict` |
| SEC-018 | `server/shares.go` trimmed blank-password checks | `TestSharePolicyRejectsABlankPassword`, `TestSharePolicyCannotBeClearedByEmptyPassword` |
| SEC-019 | `internal/store/scan_pg.go` (`ErrNotFound` → `(false, nil)`), `server/admin_av.go` tolerance | `TestAdminRescanAdoptsContentWithNoVerdict`; PG half of the conformance suite when `TEST_DATABASE_URL` is set |
| SEC-020 | `migrations/0028`, `internal/external/sftp.go`, `internal/mount/service.go`, `internal/server/mounts.go` | `TestSFTPRefusesAMismatchedHostKey`, `TestSFTPRefusesAnUnpinnedMount`, `TestSFTPTrustOnFirstUseCapturesTheKey`, `TestSFTPMountWithoutAHostKeyIsRefused`, `TestMountHostKeyRotationIsAdminOnly` |
| SEC-021 | `internal/av/gate.go`, `cmd/newcloud/main.go` | `TestGateStillBlocksAKnownInfectionWhenScanningIsDisabled` |
| SEC-022 | `internal/server/files.go` (`openGatedContent`), `internal/storage/blobstore/blobstore.go` | `TestOpenWithAnExplicitAddressServesThatAddress`; `TestAMissingContentFileIsReportedAsStorageDamage` and the AV lifecycle suite |
| SEC-023 | fix pending: `internal/fence`, `consistency.OpenLive` not wired | `TestTreeLayoutHasNoHandleIdentityProofYet` pins the current window (characterization; flip to a refusal test when CS-28 lands) |
| SEC-024 | `internal/server/contentsearch.go` per-hit `download` check | `TestAContentHitRequiresDownloadNotMerelyRead` (verified to fail without the check) |
| SEC-025 | `store.PinMountHostKey` (memory + PG), `mount.Service.recordHostKey` | `TestConformance/Mounts` first-use capture cases; `TestSFTPTrustOnFirstUseCapturesTheKey` |

## Status dimensions

One status cannot express the difference between "the code exists", "someone reviewed it", "it ran",
and "it is fit for production". These are tracked separately:

| Dimension | Status (2026-12-04) | Basis |
| --- | --- | --- |
| Implementation | COMPLETE for SEC-001…022 and SEC-024/025; **SEC-023 OPEN** (tree layout, CS-28) | source + tests in this tree |
| Code review | APPROVED for rounds 1–5 (SEC-001…022); SEC-024/025 and the Go 1.27/ADR batch under review | independent reviewer |
| Runtime verification | **VERIFIED for the CS-02 paths** | CI runs 47270029745 and 47298868035 (Go 1.27.4): PostgreSQL 17 + real clamd, structured evidence gate, zero skips |
| Integration acceptance | **PENDING** | no physical client device has connected; CS-14 owns it |
| Production readiness | **NO-GO** | SEC-023 (tree binding), remaining live paths, real clients and benchmarks outstanding |

An APPROVE in the code-review dimension does not imply any of the others.

## Verdicts

| Round | Verdict | Blocking findings | Outcome |
| --- | --- | --- | --- |
| 1 | **REJECT** | 3 P1, 3 P2 | All fixed and pinned: SEC-012 … SEC-016 |
| 2 | **REJECT** | 1 P1 (PostgreSQL reset divergence) | Fixed and pinned: SEC-019 |
| 3 | **APPROVE** | none | Covered the change set up to `b5868d8` |
| 4 | **REJECT** | 1 P1 (WebDAV still gated then opened by path) | Fixed in `internal/contentgate`; SEC-022 corrected |
| 5 | **APPROVE** | none | SEC-020, SEC-021, SEC-022 all accepted as they stand |
| 6 | **APPROVE WITH CONDITIONS** | 1 condition: SEC-023 must stay open (tree-layout binding) | Accepted — SEC-023 is recorded OPEN, production NO-GO. Nits: evidence tool now requires package identity; ADRs carry an explicit "proposal, not current behaviour" line; rotation CAS tracked as CS-29 |

Round 4 is the reason the process is worth its cost: the first SEC-022 fix covered the server's
byte routes and left the sync surface — the one desktop clients use — with the same race. A review
that only re-read the files named in the diff would not have found it; this one traced every read
path to the gate.

The reviewer was a separate agent working from the source, not from this document, and it was told
to find blocking defects. Its final verdict also confirmed the pgx `ErrNoRows` reading
independently. What it did **not** do — and said so — is execute anything against PostgreSQL or a
live clamd. An APPROVE from a code review is not a production-readiness verdict, and this document
does not treat it as one; see `docs/verification/test-matrix.md`.

## Open items (not fixed here)

1. **PostgreSQL runtime verification.** The migration and `scan_pg.go` compile, and the shared
   conformance suite covers both backends, but no PostgreSQL instance was available in this
   environment. `TestConformance` skipped the PG half. This must run in CI before acceptance.
2. **Real clamd/EICAR integration.** The protocol is tested against a fake daemon and the worker
   against a fake scanner. No real clamd was available.
3. **Indexing before a verdict.** `search.index` still extracts text from pending content. Hits are
   filtered at query time, so the text is not returned; an index operator could still read it.
4. **External mounts have no content-security lifecycle.** Remote bytes have no local SHA-256 and
   are not scanned. Their guarantees are best-effort by construction; this must be explicit in the
   product, not implied.
5. **Enabling scanning on an existing deployment.** Prior content has no verdict and is denied by
   the default posture until rescanned. `POST /api/admin/av/rescan` pages through live files; a
   deployment-specific runbook step is still needed.
6. **No engine/signature epoch.** A ClamAV signature update does not invalidate `clean` verdicts;
   an administrator must rescan. A scanner-version column and a background re-evaluation are the
   design fix.
