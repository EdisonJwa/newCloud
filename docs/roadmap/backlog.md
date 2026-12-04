# Development backlog — 2026-12-04

Ordered by dependency, not by enthusiasm. Status vocabulary is the program's: NOT STARTED,
RESEARCHING, DESIGNING, IMPLEMENTING, VERIFYING, BLOCKED, REVIEW REQUIRED, ACCEPTED.

Status here is the **implementation** dimension. Code review, runtime verification, integration
acceptance and production readiness are tracked separately in
`docs/security/security-findings.md`.

## Security baseline in this pass

| ID | Item | Status | Evidence |
| --- | --- | --- | --- |
| SEC-001..019 | Content-security lifecycle, sharing-policy enforcement, WebDAV ACL, remote-audit failure semantics, plus three rounds of independent review | REVIEW REQUIRED | `docs/security/security-findings.md`; tests named there |

The independent reviewer's verdict progressed REJECT → REJECT → **APPROVE**. Round 2 found a
PostgreSQL-only defect (SEC-019) that a fully green in-memory suite could not catch. The status
stays REVIEW REQUIRED rather than ACCEPTED until CS-02 has a green CI run with raw evidence: the
review approved the code as read, and neither the implementer nor the reviewer executed it against
the database and daemon it targets here.

## Wave 1 — close the correctness gaps that remain

### CS-02 — Execute the content-security verification matrix

- **Priority:** P0. **Status:** VERIFYING (CI gate implemented; PostgreSQL and live-clamd cases
  executed green on 2026-12-04, run 47265235367; remaining publish/read paths listed below).
- **Problem:** migration `0027` and `scan_pg.go` had not run against PostgreSQL, and no real clamd
  had judged a byte. That gap hid SEC-019.
- **Solution (landed):** the `test` job runs PostgreSQL 17 and `clamav/clamav:1.4`
  (`StreamMaxLength=1M`) as service containers, exports `TEST_DATABASE_URL` and `TEST_CLAMD_ADDR`,
  and sets `REQUIRE_INTEGRATION=1`, which turns a missing dependency into a failure rather than a
  skip. A follow-up step greps the raw log for PASS on the SEC-019 conformance case, live EICAR
  detection and the end-to-end quarantine, and fails on any SKIP.
- **Covered:** fresh install; migration 0026→0027 with representative data; full store conformance;
  memory/PostgreSQL parity; SEC-019; enqueue atomicity; job dedupe; concurrent overwrite; admin
  rescan of unscanned content; audit-failure rollback; application-role DML; SFTP pinning is
  follow-on, not part of this matrix.
- **Still to add:** tus and legacy resumable upload paths in the live EICAR matrix (currently REST,
  WebDAV and the worker end to end; tus/resumable are covered in memory only), and the tree layout
  against the live daemon.
- **Acceptance:** raw CI log + run URL attached to the status report; zero SKIP in the integration
  log; every listed path exercised. The first half is met
  (`docs/verification/test-matrix.md` quotes the run); the second is not — tus, legacy resumable,
  drop-box, COPY, versions, previews and ZIP against the live daemon, plus the tree layout, remain
  in-memory only.
- **Depends on:** CI runners. **Complexity:** S (done) / S (remaining paths).

### CS-01 — Migrate the web client to tus

- **Priority:** P0. **Status:** VERIFYING — implemented on `integration/cs01-tus` (draft PR #2),
  CI green including 55 client tests and the embedded-bundle check. Browser E2E UNVERIFIED.
- **Evidence:** `web/src/api.ts` called `/api/files/uploads`; `api-types.ts` marks it DEPRECATED and
  the server's tus implementation is complete (`internal/server/tus.go`).
- **Problem:** the browser uses the protocol the server is retiring; parallel/resumable uploads are
  already implemented server-side but unused by the shipped UI.
- **Reference:** tus 1.0.0; `tus-js-client` 4.x; oCIS uses tus.
- **Solution:** adopt `tus-js-client` without assuming it implements tus extensions automatically.
  Verify: SHA-256 checksum generation and submission; concatenation; parallel uploads; resume after
  browser reload; resume after server restart; account-scoped upload fingerprints; changed-file
  detection; session expiration; cancellation; quota enforcement; completion under the pending-scan
  policy; existing upload UX.
- **Alternative:** keep the old protocol indefinitely (rejected: two implementations, one untested).
- **Depends on:** none. **Complexity:** M.
- **Security/migration:** no schema change; legacy routes stay until their deprecation window closes
  and remaining consumers are verified — do not remove them because the new path exists.
- **Acceptance:** no production call to `/api/files/uploads` by default; reload/restart resume
  proven in a real browser E2E; checksum mismatch test; legacy route answers `410` only after the
  window. The default path is now tus and the unit/server tests are green, but the **browser E2E is
  still outstanding**, so this item is not ACCEPTED.
- **Verification:** browser E2E, not typecheck or a screenshot.

### CS-03 — Quarantine namespace (ADR before code)

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** infected bytes stay in the content store; the hash verdict blocks reads, but there is
  no forensic copy, no administrator-only purge, and no export for analysis.
- **Constraint:** do not move shared content-addressed objects into a separate prefix without
  proving reference integrity. Evaluate the design against deduplication, shared blob references,
  reference counting, garbage collection, version history, trash, backup/restore, false-positive
  release, legal hold and crash recovery; preserve ADR-0013's guarantees.
- **Required deliverable:** an ADR comparing (a) logical isolation (state + admin API only),
  (b) a forensic copy, and (c) physical relocation, before any implementation.
- **Reference:** oCIS `abort` leaves the file in an uploads area; Azure/SharePoint quarantine.
- **Depends on:** CS-02, ADR approved. **Complexity:** M–L. **Migration:** no destructive SQL before
  the ADR.
- **Acceptance:** infected content is absent from normal reads; only admin routes reach it; purge is
  audited; restore-from-trash cannot re-expose it; a deduplicated clean reference is not destroyed
  by quarantining one owner's copy.

### CS-04 — Signature epoch and scan generations

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** a ClamAV signature update does not invalidate `clean`; old content stays clean
  forever. A rescan resets a verdict to `pending`, so a naive sweep would create a read outage.
- **Solution:** store `engine_version`/`signature_epoch` (and, where needed, a scan generation) with
  each verdict. Coordinate with stale-job handling and administrative release: a job from an older
  generation must not overwrite a newer verdict, and a release must name the generation it applies
  to. Define explicitly whether content stays readable during re-evaluation — the default should
  keep the last verdict in force until a new one lands, not drop to pending.
- **Depends on:** CS-02. **Complexity:** M.
- **Acceptance:** bumping the epoch re-queues clean content without a read outage; a detection
  during re-scan blocks reads immediately; a stale job is ignored; release is generation-scoped.

### CS-05 — External mounts: explicit content policy

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** remote bytes have no local hash and are unscanned. The docs must not imply parity.
- **Solution:** declare provider capabilities and a trust mode per mount (`strict` /
  `best-effort` / `read-only`), surface it in the API, and optionally support scan-on-import (copy
  into the lifecycle). No pretend hashes. Coordinate with CS-09 and with SFTP host authentication:
  a mount that cannot authenticate its remote is not strict, whatever else it is.
- **Acceptance:** API reports the mode; strict providers refuse operations whose guarantees cannot
  be established; the limitations page matches the code.

### CS-06 — First-class team spaces

- **Priority:** P1. **Status:** DESIGNING (research complete; ADR + owner approval required).
- **Evidence and design:** `docs/architecture/team-spaces.md` (2026-12-04): namespace registry,
  owner-independent lifecycle, last-manager handling, per-space quota and trash, space roles,
  cross-namespace COPY-as-import, `/remote.php/dav/spaces/<id>/`, event-time audit attribution,
  non-destructive adoption of creator-bound spaces.
- **Constraint:** no destructive schema migration before ADR review and Project Owner approval.
- **Depends on:** ADR accepted. **Complexity:** L (XL if tree-layout conversion or managed client
  sync enters scope). **Migration:** the risky one — manifest, dry run, one space at a time.
- **Acceptance:** creator deletion does not delete the space; custody transfer; per-space quota
  enforced; WebDAV and web both reach it; migration verified on a copy; full list in the design
  document.

### CS-07 — Nextcloud chunked upload v2

- **Priority:** P1. **Status:** NOT STARTED.
- **Evidence:** capabilities currently refuse chunking; clients fall back to one-request uploads.
- **Corrected acceptance criterion:** chunked uploads must support files **larger than a
  single-request or chunk-size limit** while still enforcing the configured total-file-size limit
  and quota. **Chunking must not bypass `limits.max_file_bytes`**: the assembled size is checked
  against the limit and the quota at finalization, not per chunk.
- **Also verify:** stable file identifiers across chunks, permissions, ETags, conflict handling,
  quota enforcement, cancellation and finalization. Real official clients are the acceptance
  authority; protocol simulation is not.

### CS-08 — Sharing-policy reconciliation for existing shares

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** a policy change applies to new shares and mutations, not existing rows. A pre-policy
  share stays passwordless or non-expiring after the posture changes.
- **Solution:** a report of non-compliant shares plus an explicit operator action (expire, revoke,
  or grandfather). Never silently rewrite; the action and its scope are audited.
- **Acceptance:** the report is accurate; the action is audited; access afterwards matches the
  policy; no share is modified without an operator decision.

## Wave 2 — product depth

| ID | Item | Priority | Status | Depends |
| --- | --- | --- | --- | --- |
| CS-09 | Durable external-operation journal: intent before remote mutation, operation ids, idempotency where supported, conditional writes, explicit UNKNOWN/RECONCILIATION REQUIRED outcomes, crash recovery, audited reconciliation, provider capability declarations. **Promoted to P1**: a 503 after a successful remote operation is not fail-closed auditing, and atomicity across PostgreSQL and a provider is not claimed. Strict mode refuses operations whose guarantees cannot be established. | P1 | DESIGNING | CS-05 |
| CS-10 | Defer search extraction until a clean verdict; invalidation/removal when content becomes infected or its state changes. **Promoted to P1**: query-time filtering does not prevent pending/infected content entering the index. Preserve ADR-0017's trust boundary. | P1 | DESIGNING | CS-02 |
| CS-11 | Import from Nextcloud export / generic WebDAV, with dry-run and integrity manifest | P2 | NOT STARTED | — |
| CS-12 | SMB and S3-compatible external mounts | P2 | NOT STARTED | CS-05 |
| CS-13 | SCIM 2.0 users/groups and deprovisioning. **Promoted to P1**: SCIM was in ADR-0001's identity architecture from the start. Review actual Pocket ID interoperability and supported SCIM behaviour; coordinate provisioning, deprovisioning, group sync, session revocation, App Password revocation, and future Team Space ownership. Configuration fields are not an implemented protocol. | P1 | RESEARCHING | — |
| CS-14 | Real client matrix: Windows, macOS, Linux, Android, iOS, rclone, Explorer/Finder | P2 | NOT STARTED | CS-07 |
| CS-15 | Alerts and metrics for scan backlog/age and denied-read rate | P2 | NOT STARTED | CS-02 |

## Security scope not covered by Phase 0

These exist so that "Phase 0 was reviewed" is never read as "security is accepted". None is
claimed as done.

| ID | Item | Priority | Status |
| --- | --- | --- | --- |
| CS-21 | Systematic IDOR/BOLA and cross-namespace authorization sweep over every id-addressed route and every read surface | P0 | NOT STARTED |
| CS-22 | OIDC and session lifecycle audit: discovery, JWKS rotation, back-channel logout, session fixation, token replay, app-password scope enforcement | P1 | NOT STARTED |
| CS-23 | Audit cryptography review: chain construction, anchor signing, verification, prune/archive integrity | P1 | NOT STARTED |
| CS-24 | Thumbnail and document-processing isolation: decoder sandbox, resource limits, malformed input | P1 | NOT STARTED |
| CS-25 | SSRF review across every outbound request (mounts, OIDC, search, S3, mail, webhooks) | P1 | NOT STARTED |
| CS-26 | Resource-exhaustion review: per-request memory/CPU/disk amplification, connection and upload caps | P2 | NOT STARTED |
| CS-27 | Content-integrity model: end-to-end hash verification on read, corruption detection and repair policy | P2 | NOT STARTED |
| CS-29 | Host-key rotation should be a compare-and-set on the expected previous fingerprint (`RotateHostKey` currently writes by id). A replayed admin rotation can restore an older pin; a stale TOFU dial cannot. P3. | P3 | NOT STARTED |
| CS-28 | Wire the ADR-0013 publication fence into production: writer intents around physical publish + metadata commit, reader intents around resolve/gate/open (`consistency.OpenLive`), covering tree-layout GET/HEAD/Range, DAV PUT/COPY/MOVE, uploads, share uploads and thumbnails. Until then the tree profile carries SEC-023 and is not production-ready for the scan-verdict binding class. | P0 (tree profile) | NOT STARTED |
| PQC-01 | PQC and cryptographic agility implementation program (Owner approved D1–D7). **D1 done**: Go 1.27.0 floor, 1.27.4 toolchain, golden compatibility suite merged. ADRs 0025–0029 proposed for D2/D3/B/C/D/D5. | P1 | DESIGNING |

## Wave 3/4 — enterprise and production proof

| ID | Item | Priority | Status |
| --- | --- | --- | --- |
| CS-16 | Retention/legal hold integrated with GC, trash, and versions | P2 | RESEARCHING |
| CS-17 | Real S3/MinIO/Ceph/R2 interoperability runs | P2 | BLOCKED (credentials) |
| CS-18 | Performance workloads (1M files, 500 users, 100 GB uploads) and fault injection | P2 | NOT STARTED |
| CS-19 | HA evaluation only after single-node limits are measured | P3 | NOT STARTED |
| CS-20 | Office/WOPI decision (scope change; requires ADR and owner approval) | P3 | NOT STARTED |

## Deliberate non-goals (unchanged)

Email/calendar/contacts/chat/video, app marketplace, self-built Office editor, built-in LLM
platform, mandatory Kubernetes, unnecessary microservices, a native client ecosystem before the
protocol work is done.
