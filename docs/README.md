# newCloud documentation

This directory is the documentation hub for newCloud. It is organized by task, not by when a
document was written.

## New to newCloud

| Document | What it answers |
| --- | --- |
| [Quick start](guides/quickstart.md) | Running locally and signing in |
| [Architecture](reference/architecture.md) | Components and request flow |
| [Configuration](guides/configuration.md) | Each configuration key and its default |
| [Deployment](guides/deployment.md) | A production deployment that does not lose data |
| [Docker deployment runbook](guides/docker-deployment.md) | Step-by-step: a fresh host to a working instance behind your own reverse proxy |
| [Nextcloud desktop and mobile clients](guides/nextcloud-clients.md) | Connecting the official clients, and the boundaries they meet |
| [Limitations](guides/limitations.md) | What is deliberately not implemented |

## Operating a deployment

| Document | What it covers |
| --- | --- |
| [Operations](guides/operations.md) | Health checks, metrics, alerts, audit verification, backups, key rotation |
| [Restore drill runbook](../deploy/backup/restore-drill.md) | Backup order, restore order, PITR, and the drill record |
| [Audit failure policy](../deploy/audit-failure-policy.md) | Why audited writes fail closed, and what clients see |
| [OIDC key rotation](../deploy/oidc-key-rotation.md) | Discovery, rotation, and the nine verification-failure outcomes |
| [Alert runbook](../deploy/monitoring/runbook.md) | What each alert means and the first three things to check |

## Reference

| Document | What it covers |
| --- | --- |
| [Functional requirements](reference/functional-requirements.md) | The requirements baseline and the gap analysis that drove the build |
| [Implementation record](reference/implementation-record.md) | Which contracts are implemented, which tests pin them, and what remains open |
| [ADR-0013 implementation record](reference/adr-0013-implementation-record.md) | Phase 0 regression evidence and Phase 1 consistency-foundation status |
| [Interface design](reference/interface-design.md) | The Atlas direction: layout, tokens, components, and interaction rules |
| [Interface redesign: Atrium](reference/interface-atrium.md) | Why the first two directions failed, and the structure that replaced them |
| [Cirrus 9.1 integration plan](reference/cirrus-9.1-integration-plan.md) | Freeze record, gap matrix, API/database changes, and phased plan for adopting the approved Cirrus 9.1 design |
| [Cirrus 9.1 UI implementation record](reference/cirrus-9.1-ui-implementation.md) | What the client now implements on Serein UI: the shell, routing, surfaces, the differences the server contract forced, and the evidence |
| [Browser-only failures](reference/browser-only-failures.md) | Two defects that only appeared in a real browser, and the guards added afterward |
| [Full review and competitive assessment, 2026-10-24](reference/review-2026-10-24.md) | An independent review of the current tree: verified state, defect register, and how the product compares with Nextcloud, ownCloud/OpenCloud, Seafile, SFTPGo and the single-binary field |

## Program records (2026-12-04)

| Document | What it answers |
| --- | --- |
| [Competitive analysis](research/competitive-analysis.md) | Implementation-level comparison: antivirus lifecycles, client protocols, spaces, sharing policy, licensing |
| [Feature parity matrix](research/feature-parity-matrix.md) | Re-verified status at HEAD; supersedes the 2026-10 matrix |
| [Security review method](security/security-review.md) | Scope and constraints of the Phase 0 audit |
| [Security findings](security/security-findings.md) | Every confirmed finding, its evidence, fix, and residual risk |
| [Development backlog](roadmap/backlog.md) | Prioritized, dependency-ordered work with acceptance criteria |
| [Verification record](verification/test-matrix.md) | Commands, results, CI evidence, and what remains UNVERIFIED |
| [Real-client acceptance](verification/real-clients.md) | Per-client profiles, procedures and what remains UNVERIFIED (CS-14) |
| [Performance baseline](verification/performance-results.md) | Reproducible numbers recorded before namespace and cryptographic changes |
| [Team Spaces architecture](architecture/team-spaces.md) | Research and recommended design for CS-06, with rejected alternatives and migration risk |
| [PQC research](research/pqc/README.md) | Cryptographic inventory (CBOM), threat model, dependency readiness, migration candidates — research only |

## Decision records

ADRs are immutable once accepted. A change of decision is a new ADR that supersedes the old one;
the old one stays in the repository with its original date.

| ADR | Decision | Status |
| --- | --- | --- |
| [0001](adr/0001-scope-and-language.md) | Product scope, non-goals, and Go as the implementation language | Accepted |
| [0002](adr/0002-backend-skeleton.md) | Backend skeleton, the two credential systems, and WebDAV implementation strategy | Accepted |
| [0003](adr/0003-storage-layout.md) | Optional `blob` and `tree` storage layouts behind one interface | Accepted |
| [0004](adr/0004-metadata-store.md) | Metadata store contract and transaction boundaries | Accepted |
| [0007](adr/0007-s3-storage.md) | S3-compatible object storage as a second backend | Accepted |
| [0008](adr/0008-resumable-uploads.md) | Resumable chunked uploads without tus or S3 multipart | Accepted, wire protocol superseded by ADR-0016 |
| [0012](adr/0012-cursor-contract.md) | Cursor pagination for directory listings | Accepted |
| [0013](adr/0013-file-operation-consistency.md) | Operation-private staging, conditional publish, and the file-operation correctness contract | Accepted (v2.1.1) |
| [0015](adr/0015-nextcloud-client-compatibility.md) | Nextcloud client compatibility as a protocol subset, and the login-flow credential handshake | Accepted |
| [0016](adr/0016-tus-upload-protocol.md) | tus 1.0.0 as the resumable upload protocol; ADR-0008's durability machinery kept | Proposed |
| [0017](adr/0017-search-engine-posture.md) | Optional content-search engine; the index is a cache and never authorises | Proposed |
| [0018](adr/0018-content-security-lifecycle.md) | Content-security verdicts keyed by SHA-256, pending-state read gate, monotonic states | Proposed |
| [0019](adr/0019-team-spaces.md) | Team Spaces as typed namespaces: registry, governance, quota, audit attribution, non-destructive adoption | Proposed |
| [0020](adr/0020-quarantine-by-content-hash.md) | Quarantine by content hash, optional forensic copies, release distinct from clean | Proposed |
| [0021](adr/0021-scan-generations-and-signature-epochs.md) | Scan generations, engine identity, signature epochs; stale jobs cannot overwrite newer decisions | Proposed |
| [0022](adr/0022-search-extraction-gate.md) | Extraction gate for search and previews, derivative invalidation | Proposed |
| [0023](adr/0023-durable-external-operation-journal.md) | Durable external-operation journal; confirmed/unknown outcomes, reconciliation | Proposed |
| [0024](adr/0024-external-content-trust-policy.md) | External content trust modes and provider capability declarations | Proposed |
| [0025](adr/0025-cryptographic-key-lifecycle.md) | Key identifiers, versions, rotation and recovery across the five key domains | Proposed |
| [0026](adr/0026-dual-signature-audit-checkpoints.md) | Ed25519 + ML-DSA-87 dual-signed audit checkpoints, fail-closed transition | Proposed |
| [0027](adr/0027-evidence-renewal.md) | Additive, independently timestamped evidence renewal | Proposed |
| [0028](adr/0028-release-authenticity.md) | Dual-signed release manifests and provenance | Proposed |
| [0029](adr/0029-encrypted-backup-and-restore.md) | Encrypted backup and restore with established formats, verified by a drill | Proposed |

## Conventions

- **Documents cite tests.** Any test name in backticks must exist in `cmd/` or `internal/`.
  `TestDocumentsCiteOnlyRealTests` enforces it.
- **Status tables are current.** A gap row that claims something is missing after it has been
  implemented is a defect. `TestGapTableDoesNotClaimClosedGapsAreOpen` and
  `TestGapTableDoesNotClaimMeasuredThingsAreUnmeasured` check the gap table in the implementation
  record.
- **Links are relative.** Documentation moves as a tree; absolute repository paths break on forks
  and in rendered views.
- **Code fences carry a language.** Commands must be executable as written.
- **Numbers carry units and dates.** A measurement without a date is not evidence.
