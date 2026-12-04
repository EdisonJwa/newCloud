# Feature parity matrix — verified at HEAD, 2026-12-04

This supersedes the matrix dated 2026-10-25 (`feature-parity-2026-10.md`), which predates the
external-mount wiring, the AV lifecycle, the sharing-policy work, and the Nextcloud compatibility
bootstrap. Statuses describe the source at `b5868d8` (2026-12-04; HEAD moved from `78c069a` during the pass),
not vendor marketing and not this repository's prose.

**Markers.** Every cell carries one, because "implemented" alone hides the difference between a
shipped feature, an app, a paid edition, and a claim nobody checked:

| Marker | Meaning |
| --- | --- |
| ✅ native verified | Implemented in the product's own code and reachable in a normal deployment; verified at the pinned tag. |
| ◐ partial | Real but bounded: a subset of the job, an experimental path, or a server feature whose client half is missing. |
| 🔌 optional integration | Works only with an add-on, app, external service, or non-default component. |
| 💰 commercial-only | Documented as a paid-edition feature, or absent from the community source and offered only commercially. |
| ❓ unverified | No primary source established the claim in this pass, including cases where a feature could not be found in a service list, repository tree, or documentation set. The cell states what was checked; it is not proof of absence. |
| ✗ absent | Verified not implemented (or not offered in the edition/source checked), but not a stated non-goal — a gap, not a decision. |
| ⊘ deliberate non-goal | Stated by the vendor or by newCloud's ADRs. |

newCloud is Apache-2.0. Nextcloud server is AGPL-3.0-only, Seafile server AGPL-3.0 + OpenSSL
exception (Pro proprietary), Pydio Cells AGPL-3.0 (enterprise features proprietary), oCIS and
OpenCloud Apache-2.0. No GPL/AGPL source was copied into this tree; competitor facts below are cited
from tags, source paths, and documentation in [competitive-analysis.md](competitive-analysis.md) §7.

## Core file platform

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Browse, upload, download, rename, move, copy, trash, versions | ✅ Implemented | `internal/server/files.go`, `internal/dav` | Both layouts behind one contract suite. Tree-layout versions are recorded but not retained; restore answers `409 no_version_content`. |
| Resumable uploads (server) | ✅ Implemented | `internal/server/tus.go`, `internal/upload` | tus 1.0.0; durable staging; crash and graceful-restart recovery; out-of-order chunks; checksum per chunk. |
| Resumable uploads (web client) | ◐ Partial | `web/src/api.ts`, `web/src/upload.ts` | Browser still uses the deprecated `/api/files/uploads` protocol; migration to tus is the top Wave 1 item. |
| Content security / antivirus | ◐ Implemented, with stated limits | `internal/av`, `internal/worker/av.go`, migration `0027` | Hash-keyed verdicts, pending gate, all local write paths, admin rescan/release. No forensic quarantine namespace; external mounts are outside it. |
| Blob and tree layouts | ✅ Implemented | `internal/storage/blobstore`, `internal/storage/tree` | Tree versions remain non-restorable by design. |
| S3 backend | ◐ Partial | `internal/blob/s3` + tests | Tested against a fake; no real AWS/MinIO/Ceph run recorded in this tree. |
| ZIP download | ✅ Implemented | `internal/server/transfer.go` | Refuses a whole archive if any member is blocked. |
| Full-text search | 🔌 Optional integration | `internal/search`, `contentreader.go` | Elasticsearch optional; name search without it. Extraction covers text, Markdown and PDF; no Office, no OCR. Pending/quarantined hits filtered. |
| Favorites, tags, comments, notifications | ✅ Implemented | `internal/store/social_*`, `notifications_*` | In-app; email templates remain narrow. |
| Desktop/mobile client access | ⊘ No first-party client | `internal/nccompat`, `internal/dav`, ADR-0001, ADR-0015 | ADR-0001 scopes the product to the server plus a web app; the client strategy is WebDAV plus the Nextcloud bootstrap subset (`status.php`, OCS capabilities/user, login flow v2, `/remote.php/dav/files/<user>/`). Nextcloud chunked upload v2 is not implemented, so files upload in one request. |
| Incremental and delta synchronization | ◐ Partial | `internal/dav/dav.go`, `internal/dav/propfind.go`, `internal/dav/etags_test.go` | PROPFIND Depth:1 with directory ETags aggregated over the subtree; `REPORT`/sync-collection answers `501` deliberately, never an empty multistatus. No block-level delta protocol. |
| Files On-Demand | ✗ No client to host placeholders | ADR-0001; no VFS code in `cmd/`, `internal/` or `web/` | A WebDAV mount is a network drive, not on-demand hydration. No placeholder/VFS/Cloud-Filter/File-Provider implementation exists. |
| File conflict resolution | ◐ Partial | `internal/dav/dav_test.go`, `internal/dav/dav.go` | Server-side optimistic concurrency: stale `If-Match` → `412`, `If-None-Match: *` on an existing name → `412`, name-fold collision → `409`. No conflict copies, no merge, no resolve UI. |
| Offline behavior | ✗ Web app is online-only | `web/index.html`, `web/src/App.tsx`, ADR-0001 | No service worker/PWA cache; the app detects `offline` and refuses saves. An OS WebDAV client may cache on its own, outside newCloud's control. |
| Mobile automatic uploads | ✗ No mobile app | ADR-0001; no `android/`, `ios/` or mobile code in the repository | The capability is a client feature and there is no client. |
| Network interruption recovery | ✅ Implemented | `internal/server/tus.go`, `internal/upload`, `docs/guides/limitations.md` | Durable per-session record, fsynced after the bytes it describes; startup restores ranges; graceful stop preserves staging; overlapping acknowledged ranges are refused with `409` rather than merged. Cross-node resume is not available. |

## Sharing and identity

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Link/email/drop-box shares, password, expiry, caps, MIME/rate limits | ✅ Implemented | `internal/share`, `internal/server/shares.go` | Argon2id passwords, one-time codes, uniform 404. |
| Sharing policy engine | ✅ Implemented | `handleShareCreate`, `handleShareUpdate`, `sharePolicy` | Max/default expiry and require-password enforced on create and every PATCH shape, including clearing attempts. Existing rows are not retroactively rewritten. |
| User/group ACLs with independent bits | ✅ Implemented | `internal/authz`, `internal/server/aclmanage.go` | `read`, `create`, `overwrite`, `rename`, `delete`, `share`, `download`, `read_versions`, `manage_permissions`. |
| OIDC login, JIT provisioning, group roles | ✅ Implemented | `internal/auth` | PKCE, nonce, rotation tolerance, verified-email binding, revalidation window. |
| SCIM | ✗ No endpoint | `internal/config/unused.go`, `internal/config/configkey_ratchet_test.go` | `auth.scim_token` is parsed, validated and reported as unused; no `/scim/v2/*` handler exists. Provisioning is OIDC JIT or administrator action. This is a gap, not a declared non-goal. |
| WebDAV | ✅ Implemented | `internal/dav` | Class 1 + exclusive class 2 locks; `GET` requires `download`; `REPORT` is `501`. |
| Nextcloud desktop/mobile compatibility | ◐ Partial | `internal/nccompat`, `status.php`, OCS user/capabilities | Login flow v2 works; chunked upload v2 is absent, so clients upload one request per file. PROPFIND sync works (the clients do not require `sync-collection`). |
| Team-owned spaces | ◐ Partial | `internal/server/spaces.go`, migration `0020` | `POST/GET /api/spaces` exists and grants the group the collaborator permission set. The root is creator-bound (a deleted creator takes the space); no per-space quota, no web UI, no transferable management. |
| External storage | ◐ Partial | `internal/mount`, `internal/external`, ADR-0014 | WebDAV, FTP and SFTP mounts wired; no SMB, no S3 mount; no trash, versions or quota below a mount; no content scanning of remote bytes; chunked uploads are local-only. |

## Operations and trust

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Hash-chained audit, signed anchors, offline verify | ✅ Implemented | `internal/audit`, `internal/auditverify`, `cmd/newcloud audit` | Versioned preimage (v1/v2), Ed25519 daily anchors, `audit verify`, app role cannot UPDATE/DELETE the table. No external cryptographic review. |
| Fail-closed audited writes | ✅ Implemented | `store.ErrAuditUnavailable`, `writeStoreError` | Remote mounts report an explicit failure after the fact (no intent journal yet). |
| Metrics, alerts, runbook, restore drill | ✅ Implemented | `internal/metrics`, `deploy/monitoring`, `cmd/newcloud drill` | Single-node; no validated RTO at 40 TiB. |
| Data protection and governance | ◐ Partial | `internal/config/config.go` (`version_retention_days`, `trash_retention_days`), `internal/store/auditprune.go` | Trash and version windows (0 = keep forever) and audit prune. No legal hold, no retention policy engine, no per-space retention. |
| Encryption and key management | ◐ Partial | `internal/blob/s3/s3.go`, `internal/mount/secret.go`, `docs/guides/limitations.md` | No E2EE and no application-managed content keys/KMS. S3 SSE (`sse-s3`/`sse-kms`) opt-in; mount credentials AES-256-GCM. TLS terminates upstream. |
| PQC readiness | ◐ Transport hybrid, trust classical | `docs/research/pqc/`, `go.mod`, `internal/external/sftp.go`, `internal/auditverify/sign.go` | Go 1.27 (the project's floor) offers `X25519MLKEM768` on outbound TLS by default; the SFTP client's SSH library prefers `mlkem768x25519-sha256`; Caddy 2.10+ negotiates `x25519mlkem768` inbound. Certificates are still RSA/ECDSA, audit anchors are one unrotated Ed25519 key, no PQC policy/config exists, and the binary cannot observe the proxy's negotiated group. |
| HA / scale-out | ⊘ Deliberate non-goal | `internal/lease`, ADR-0013 | One writer enforced by a PostgreSQL advisory lease with fail-stop. Multi-region active-active is a declared non-goal. |
| Import/migration | ⊘ Export only | `cmd/newcloud/export.go`, `docs/guides/limitations.md` | `newcloud export --user` writes a verified tree plus a standalone JSON manifest (files + metadata; not versions, trash, ACLs or share links). No import path from Nextcloud, WebDAV or a previous newCloud. |
| Resource consumption | ✅ Single binary | `go.mod`, `cmd/newcloud/main.go`, `internal/store/bench_test.go` | No Redis, no message queue, embedded migrations. No measured performance figures: benchmark coverage is metadata-only and in-memory; idle memory, upload throughput and concurrent-walk figures are not measured (❓). |
| Deployment complexity | ✅ Single binary + PostgreSQL | `cmd/newcloud/main.go`, `deploy/`, `docs/guides/deployment.md` | One binary, embedded migrations, a reference compose file. The operational cost is two origins (`public_url` ≠ `usercontent_url`), a manual application-role password, and a single filesystem for `blobs/` + `blobs/tmp/`. |
| Office, chat, calendar, app store | ⊘ Deliberate non-goal | ADR-0001 | Revisit only by product decision. |

## Verified properties worth protecting (do not regress)

These are verifiable properties of this tree. They are not claims that competitors are bad, and they
do not follow from a feature merely existing.

1. Cryptographically verifiable audit trail with external anchors and offline verification.
2. Fail-closed auditing; remote operations no longer report false success.
3. Content-security verdicts bound to immutable content hashes, with a read gate on every local
   route — a construction whose verdict key and read gate are compared with Nextcloud's mutable
   fileid key and oCIS's per-upload event in [competitive-analysis.md](competitive-analysis.md) §1.
4. Split-origin content serving and share-link hardening (Argon2id, throttles, one-time codes,
   uniform 404, per-session download caps).
5. Two storage layouts behind one contract suite, including a tree layout that `ls`/`rsync` can
   inspect.
6. Single static binary, embedded migrations, no mandatory Redis or message queue.

## The honest gaps that matter competitively

1. **No first-party desktop or mobile client.** The product rides on WebDAV and a compatibility
   subset; there is no files-on-demand, offline app, or mobile auto-upload story of its own.
2. **Browser still uses the deprecated upload protocol** while the server speaks tus.
3. **Team spaces are creator-bound and have no UI or enforced per-space quota.**
4. **Nextcloud chunked upload v2** is the concrete client gap; `REPORT` is not.
5. **No import path** from Nextcloud or generic WebDAV.
6. **No SMB/S3 external mounts**, and no trash/versions/quota below a mount.
7. **No legal hold**, no retention policy engine, no E2EE, no content KMS.
8. **No DAST/real-backend validation** for S3 and no recorded real-client matrix.
9. **No engine-version re-evaluation** after antivirus signature updates.
10. **PQC is runtime-provided transport only.** Hybrid key exchange is offered by default by Go and
    Caddy, but certificate authentication is classical, the audit anchor key is a single Ed25519 key
    with no rotation, and nothing in the product can attest which group a deployment negotiated.

## Cross-vendor matrix (2026-12-04)

Same rows and markers as [competitive-analysis.md](competitive-analysis.md) §0; that section carries
the full source IDs and §7 the pinned tags. Edit both together.

| Capability | newCloud | Nextcloud | OpenCloud | oCIS | Seafile | Pydio Cells | Evidence |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Desktop/mobile client experience | ⊘ No first-party client; WebDAV + Nextcloud bootstrap subset | ✅ Desktop 35.0.5, Android 35.1.0, iOS 35.3.0 | ✅ Desktop 5.0.0, Android, iOS | ✅ Desktop 7.1 (Infinite Scale only), Android 4.7, iOS 12.7 | ✅ Desktop 9.0.22, Android 4.0.16, iOS 4.0.9, SeaDrive 3.0.18 | ◐ Android light client; Cells Sync 0.9.4 (2023-02); no iOS app found | NEW-0, NEW-3; NC-1, NC-14; OC-2, OC-4; OCIS-2, OCIS-3; SF-12; PY-2, PY-3 |
| Incremental and delta synchronization | ◐ PROPFIND ETag walk; `REPORT` 501 | ◐ PROPFIND ETag walk; no `sync-collection` | ◐ Reva REPORT search/filter only; space ETag aggregation | ◐ Same Reva surface; space ETag aggregation | ✅ Rabin CDC block-level delta | ◐ Client indexation; desktop client stale | NEW-1; NC-13; OC-6; OCIS-7; SF-1; PY-2 |
| Files On-Demand | ✗ No client placeholders | ✅ cfapi / openvfs / suffix / xattr | ✅ cfapi; openvfs experimental | ✅ Desktop 7.1 virtual filesystem | ✅ SeaDrive placeholders + cache control | ❓ No VFS implementation found | NC-1; OC-2, OC-3; OCIS-2; SF-9; PY-1, PY-2 |
| File conflict resolution | ◐ 412/409 preconditions; no conflict copies | ✅ Conflicted copy + resolve dialog | ✅ Desktop conflict handling + test | ✅ Desktop conflict docs | ✅ `SFConflict` rename | ❓ No conflict logic found | NEW-15; NC-1, NC-5; OC-2; OCIS-2; SF-2; PY-1 |
| Offline behavior | ✗ Online-only web app; OS mount controls caching | ✅ Desktop/mobile offline | ✅ Desktop/mobile | ✅ Desktop | ✅ Desktop, SeaDrive, mobile | ◐ Local copies while Cells Sync runs | NEW-14; NC-1; OC-2; OCIS-2; SF-9; PY-2 |
| Mobile automatic uploads | ✗ No mobile app | ✅ Android AutoUpload; iOS not re-verified | ❓ Apps exist; no auto-upload code found | ✅ ownCloud Android camera upload assets | ✅ Android MediaBackupUploader | ❓ No upload code found in the client tree | NC-11; OC-4; OCIS-3; SF-13; PY-3 |
| Network interruption recovery | ✅ Durable tus resumption | ✅ Chunked upload v2 | ✅ tus | ✅ tusd | ✅ Commit-based sync resume | ❓ No resumable upload found | NEW-2; NC-13; OC (acceptance); OCIS-11; SF-1; PY-1 |
| Independent storage namespaces (team spaces) | ◐ Creator-bound spaces; no per-space quota or UI | 🔌 Team Folders app | ✅ Project spaces, quota, trash | ✅ Project spaces, quota, trash | ✅ Libraries as team unit | ✅ Workspaces/Cells + quota ACL | NEW-4; NC-9; OC-5; OCIS-1; SF-10; PY-4 |
| External storage | ◐ WebDAV/FTP/SFTP; no SMB/S3 mount | ✅ `files_external` app | ❓ PosixFS/S3 only; vendor says not on roadmap | ❓ Storage drivers only; SMB not short-term | ◐ S3/Ceph/Swift backends; no mounts | ◐ Local/S3/Azure/GCS datasources; no SMB/SFTP | NEW-5; NC-3; OC-10, OC-12; OCIS-8; SF-14; PY-4 |
| Enterprise identity (OIDC/SCIM) | ✅ OIDC; ✗ no SCIM | 🔌 OIDC app; 🔌 outbound SCIM app only (no SCIM server) | ✅ OIDC + LDAP; ❓ no SCIM | ✅ OIDC + LDAP; ❓ no SCIM | ◐ LDAP/OAuth; 💰 SAML; ❓ no SCIM | ❓ Connectors not in AGPL tree; commercial edition uninspected | NEW-6; NC-2, NC-8; OC-1; OCIS-1; SF-11; PY-1 |
| Data migration/import | ⊘ Export only | ◐ `files:scan`, `user_migration` app | ❓ No import command found | ◐ Internal `ocis migrate` only | ◐ Storage-backend migration only | ◐ Pydio 8 migration offered | NEW-7; NC-12; OC-1; OCIS-10; SF-14; PY-9 |
| Search and document processing | ◐ Name search; 🔌 Elasticsearch content; no Office/OCR | 🔌 Fulltextsearch + ES/OpenSearch | ✅ bleve/OpenSearch + content extraction | ✅ Metadata/content + Tika | 💰 Pro SeaSearch/ES; CE scope ❓ | ✅ bleve + optional content index | NEW-8; NC-2; OC-8; OCIS-5; SF-6; PY-5 |
| Data protection and governance (retention, legal hold) | ◐ Trash/version retention; no legal hold | 🔌 `files_retention`; ❓ no legal hold | ❓ Policies are OPA authz | ❓ Policies are OPA authz | ◐ History/trash; audit Pro; no legal hold | ❓ Policy engine is ACL/quota | NEW-9; NC-7; OC-9; OCIS-12; SF-4; PY-1 |
| Audit integrity | ✅ Hash chain + Ed25519 anchors + offline verify | ◐ `admin_audit` log lines | ◐ JSON/file audit log | ◐ Log lines; manual start | 💰 Pro DB-row audit logs | ◐ Log-pipeline audit events | NEW-10; NC-6; OC-7; OCIS-4; SF-4; PY-7 |
| Encryption and key management | ◐ S3 SSE opt-in; mount secrets AES-GCM; no E2EE/KMS | ✅ SSE app + client-side E2EE | ❓ No content-encryption service found | ❓ No content-encryption service found | ✅ Encrypted libraries (client-side, names visible) | ◐ Encryption code present; edition gating unverified | NEW-11; NC-4; OC-12; OCIS-1; SF-3; PY-6 |
| Resource consumption | ✅ One Go binary + PostgreSQL; performance ❓ unverified | ◐ PHP-FPM + DB + Redis; figure ❓ unverified | ◐ Go services; AV/bleve memory guidance | ◐ Go microservices; figure ❓ unverified | ✅ 2 GB CE / 4 GB Pro minimum | ◐ Go + DB + index; no minimum pinned | NEW-12; NC-15; OC-8, OC-11; OCIS docs; SF-7; PY-1 |
| Deployment complexity | ✅ One binary + PostgreSQL; two origins, manual role | ◐ Web server + PHP + DB + Redis + cron | ◐ Binary/compose + IdP + shared storage for HA | ◐ Binary/compose + many services + IdP | ◐ Seafile/Seahub/SeafEvents + DB + Redis | ◐ Binary + etcd/NATS/XDS topology | NEW-13; NC-15; OC-1; OCIS-9; SF-7; PY-8 |
| High availability | ⊘ Single writer lease | ✅ Multi-app-server + shared storage + Redis | ◐ Scale-out by design; no multi-node run verified | ◐ Distributed forms documented; no run verified | 💰 Pro cluster/K8s | ◐ Helm ships etcd/NATS; unverified | NEW-13; NC-10; OC-1; OCIS-9; SF-8; PY-8 |
| PQC readiness | ◐ Hybrid KEX via Go/Caddy; classical auth; Ed25519 anchors | ❓ No product-level claim found | ❓ No product-level claim found; Go runtime may inherit hybrid KEX | ❓ No product-level claim found; Go runtime may inherit hybrid KEX | ❓ No PQC claim found | ❓ No PQC claim found; Go runtime may inherit hybrid KEX | PQC-1, PQC-2; competitor PQC material not found |
