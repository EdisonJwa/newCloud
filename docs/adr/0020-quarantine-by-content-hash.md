# ADR-0020: Quarantine by content hash, with optional forensic copies

- **Status:** Proposed
- **Date:** 2026-12-04
- **Implementation status:** This is a proposal. Current code releases by writing a synthetic `clean` record with `Engine: admin-release`; there is no case table or evidence store. Do not read this ADR as a current guarantee.
- **Related:** ADR-0018 (content-security lifecycle), ADR-0013 (operation consistency), CS-03

## Context

ADR-0018 blocks infected content by SHA-256, permanently and across every reference. The current
"quarantine" is two things at once: that hash verdict (durable, global) and a move of the triggering
node to the owner's trash (presentation). There is no separate case record, no forensic copy, no
administrator-only purge, and no distinction in the access layer between a manually released
detection and a genuine clean scan — the release writes a synthetic `clean` record with
`Engine: admin-release`.

Moving shared blobs into a quarantine prefix was considered and rejected as the default: deduplicated
content is referenced by other owners and by versions, reference counting lives in the metadata
layer, and a physical move would break open handles and complicate backup/restore for a benefit the
logical deny already provides.

## Decision

1. **The deny is the quarantine.** An `infected` verdict denies every application path that turns
   content into bytes or derivatives: downloads, ranges, content origin, share downloads, versions,
   thumbnails, previews, ZIP, search extraction, and export paths that act for a user. It applies to
   every node, version and owner referencing the hash, including references created after detection.
   Disabling the scanner, changing availability settings, restoring from trash or copying the bytes
   cannot lift it.
2. **A case record accompanies the verdict.** `quarantine_cases` is keyed by hash and records the
   detection (signature, engine, scan generation), size/complete evidence, detected_at, case status,
   retention deadline, and the affected node/version snapshot used for impact analysis. The snapshot
   is evidence, not authority: the hash deny covers later references too.
3. **Release is not clean.** `POST /api/admin/av/release` records a release decision with actor,
   reason, expected detection generation, and timestamp. Access becomes allowed, but the case and
   the detection remain; the status is exposed as `released`, never as `clean`. A later complete
   scan may replace it with a genuine `clean` (ADR-0021).
4. **Forensic copies are optional and separately authorized.** An administrator may copy the bytes
   into an isolated evidence store, hash-verifying source and copy. A failed copy leaves the deny
   active and records that evidence is unavailable. Retention pins are checked by GC and are
   independent of the reference count. Legal hold (CS-16) gates evidence purge and expiry.
5. **Audit events:** `av.quarantine`, `av.evidence.capture`, `av.evidence.export`,
   `av.release`, `av.evidence.purge`, and hold placement/release. Signature names and cross-owner
   references stay in privileged surfaces, never in user notifications (SEC-013).
6. **Administrator purge** removes evidence bytes only, honours holds, and records what was removed.
   The verdict remains unless separately released.

## Alternatives

- **Physical relocation of shared blobs (default).** Rejected: dedup and version references make it
  a reference-integrity problem, and crash recovery plus backup/restore grow a new failure mode.
  Allowed only for an isolated deployment that demonstrates reference integrity, open-handle
  behaviour and restore consistency (ADR-0013).
- **Trash as quarantine.** Rejected: user-controlled, and restoring it would re-expose bytes without
  the hash deny.
- **Delete on detection.** Rejected: destroys evidence and is unrecoverable for false positives.

## Consequences

- Infected bytes remain in the normal content store. That is acceptable because access is denied by
  hash and the case record names them; an operator can capture or purge them deliberately.
- Two statuses now exist where one did (`released` vs `clean`); the API and UI must show the
  difference rather than collapsing them.
- A release is a security decision with an audit trail, not a data mutation.

## Migration

Additive: a new table and the release metadata. Existing `infected` rows are adopted as active
cases; existing `Engine=admin-release` records are classified as legacy releases with whatever audit
provenance exists. No bytes move and no reference counts change.

## Verification

Denial for deduplicated owners, old versions, restored trash, new references and scanner-disabled
operation; capture failure keeps the deny; GC racing a retention pin; hold at expiry; restore from a
snapshot that predates detection requires reconciliation before serving; release requires the
expected generation and is reported separately from clean; purge honours holds and is audited.
