# Development backlog — 2026-12-04

Ordered by dependency, not by enthusiasm. Status vocabulary is the program's: NOT STARTED,
RESEARCHING, DESIGNING, IMPLEMENTING, VERIFYING, BLOCKED, REVIEW REQUIRED, ACCEPTED.

## Accepted in this pass (review pending)

| ID | Item | Status | Evidence |
| --- | --- | --- | --- |
| SEC-001..019 | Content-security lifecycle, sharing-policy enforcement, WebDAV ACL, remote-audit failure semantics, plus three rounds of independent review | REVIEW REQUIRED | `docs/security/security-findings.md`; tests named there |

Acceptance gates still outstanding: **PostgreSQL conformance run** and **real clamd/EICAR run**.
Both are environment-blocked here (no PostgreSQL, Docker or clamd), and both are recorded as
UNVERIFIED rather than passed.

The independent reviewer's verdict progressed REJECT → REJECT → **APPROVE**, with no remaining
blocking findings. Round 2 found a PostgreSQL-only defect (SEC-019) that a fully green in-memory
suite could not catch, which is why the status stays REVIEW REQUIRED rather than ACCEPTED: the
review approved the code as read, and nobody has executed it against the database it targets.

This change set is deliberately not marked ACCEPTED on the strength of its own tests. The
implementer is not the sole acceptor, and the reviewer explicitly noted that it did not run
PostgreSQL or a live scanner either.

## Wave 1 — close the correctness gaps that remain

### CS-01 — Migrate the web client to tus

- **Priority:** P0. **Status:** NOT STARTED.
- **Evidence:** `web/src/api.ts` calls `/api/files/uploads`; `api-types.ts` marks it DEPRECATED and
  the server's tus implementation is complete (`internal/server/tus.go`).
- **Problem:** the browser uses the protocol the server is retiring; parallel/resumable uploads are
  already implemented server-side but unused by the shipped UI.
- **Reference:** tus 1.0.0; `tus-js-client` 4.x; oCIS uses tus.
- **Solution:** adopt `tus-js-client`, keep the existing upload manager UI, verify checksum per
  chunk, resume after reload and server restart, cancellation.
- **Alternative:** keep the old protocol indefinitely (rejected: two implementations, one untested).
- **Depends on:** none. **Complexity:** M.
- **Security/migration:** no schema change; removal of the old routes needs a deprecation window.
- **Acceptance:** no production call to `/api/files/uploads`; reload/restart resume E2E; checksum
  mismatch test; old route answers `410` after the window.
- **Verification:** browser E2E, not typecheck alone.

### CS-02 — Execute the content-security verification matrix

- **Priority:** P0. **Status:** BLOCKED (environment).
- **Problem:** migration `0027` and `scan_pg.go` have not run against PostgreSQL here; no real clamd
  was available.
- **Solution:** CI job with PostgreSQL 17 runs `TEST_DATABASE_URL` conformance including
  `ContentScans`; an integration job runs clamd with the EICAR sample through API, WebDAV, and
  drop-box paths.
- **Acceptance:** raw CI logs attached; EICAR upload → `409` on every read path; clean file → `200`;
  oversize → `423` under default posture.
- **Depends on:** CI runners. **Complexity:** S.

### CS-03 — Quarantine namespace

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** infected bytes stay in the content store; the hash verdict blocks reads, but there is
  no forensic copy, no administrator-only purge, and no export for analysis.
- **Reference:** oCIS `abort` leaves the file in an uploads area; Azure/SharePoint quarantine.
- **Solution:** on infection, record the verdict as today and move the object to a quarantine
  prefix/area (blob layout) or a quarantine path (tree), with an admin list/purge/export API.
- **Depends on:** CS-02. **Complexity:** M. **Migration:** new table or prefix, no destructive SQL.
- **Acceptance:** infected content is absent from the normal store; only admin routes reach it;
  purge is audited; restore-from-trash cannot re-expose it.

### CS-04 — Signature-epoch re-evaluation

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** a ClamAV signature update does not invalidate `clean`; old content stays clean.
- **Solution:** store `engine_version`/`signature_epoch` with each verdict; a background sweep
  re-queues verdicts older than the configured epoch.
- **Depends on:** CS-02. **Complexity:** M. **Acceptance:** bumping the epoch re-scans clean
  content; a detection during re-scan blocks reads immediately.

### CS-05 — External mounts: explicit content policy

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** remote bytes have no local hash and are unscanned. The current docs imply parity
  that does not exist.
- **Solution:** declare `audit_guarantees: strict|best-effort` per provider, surface it in the API,
  and optionally support a scan-on-import path (copy into the lifecycle). No pretend hashes.
- **Acceptance:** API reports the mode; strict providers refuse operations they cannot audit; the
  limitations page matches the code.

### CS-06 — First-class team spaces

- **Priority:** P1. **Status:** DESIGNING.
- **Evidence:** `internal/server/spaces.go`; root is creator-bound; no web UI; quota stored but not
  enforced.
- **Reference:** oCIS project spaces (no owner, roles, per-space quota/trash).
- **Solution:** ADR for a namespace table or group-owned roots; stable id; per-space quota, trash,
  retention, ACL scope; migration of existing creator-bound spaces; UI.
- **Depends on:** ADR accepted. **Complexity:** L. **Migration:** the risky one — needs a dry-run.
- **Acceptance:** creator deletion does not delete the space; ownership transfer; per-space quota
  enforced; WebDAV and web both reach it; migration verified on a copy.

### CS-07 — Nextcloud chunked upload v2

- **Priority:** P1. **Status:** NOT STARTED.
- **Evidence:** capabilities currently refuse chunking; clients fall back to one-request uploads.
- **Reference:** Nextcloud chunking v2 (`MKCOL /uploads/<uuid>`, numbered `PUT`, final `MOVE`).
- **Acceptance:** desktop 35.x uploads a file larger than `limits.max_file_bytes` in chunks; real
  client test recorded (not a mock).

### CS-08 — Sharing-policy reconciliation for existing shares

- **Priority:** P1. **Status:** DESIGNING.
- **Problem:** policy changes apply to new shares and mutations, not existing rows.
- **Solution:** a report of non-compliant shares plus an explicit operator action (expire, revoke,
  or grandfather). Never silently rewrite.
- **Acceptance:** report is accurate; the chosen action is audited; access after the action matches
  the policy.

## Wave 2 — product depth

| ID | Item | Priority | Status | Depends |
| --- | --- | --- | --- | --- |
| CS-09 | Durable external-operation journal (intent → remote op → audit outcome, idempotent replay) | P2 | DESIGNING | CS-05 |
| CS-10 | Defer search extraction until a clean verdict | P2 | NOT STARTED | CS-02 |
| CS-11 | Import from Nextcloud export / generic WebDAV, with dry-run and integrity manifest | P2 | NOT STARTED | — |
| CS-12 | SMB and S3-compatible external mounts | P2 | NOT STARTED | CS-05 |
| CS-13 | SCIM 2.0 users/groups and deprovisioning | P2 | NOT STARTED | — |
| CS-14 | Real client matrix: Windows, macOS, Linux, Android, iOS, rclone, Explorer/Finder | P2 | NOT STARTED | CS-07 |
| CS-15 | Alerts and metrics for scan backlog/age and denied-read rate | P2 | NOT STARTED | CS-02 |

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
