# Feature parity matrix — verified at HEAD, 2026-12-04

This supersedes the matrix dated 2026-10-25 (`feature-parity-2026-10.md`), which predates the
external-mount wiring, the AV lifecycle, and the sharing-policy work. Statuses describe the source
at `d14ada0` plus the current branch, not vendor marketing.

Legend: **Implemented** · **Partial** · **Missing** · **Optional** · **Deliberate non-goal**

## Core file platform

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Browse, upload, download, rename, move, copy, trash, versions | Implemented | `internal/server/files.go`, `internal/dav` | Both layouts behind one contract suite. |
| Resumable uploads (server) | Implemented | `internal/server/tus.go`, `internal/upload` | tus 1.0.0, durable staging; checksum per chunk. |
| Resumable uploads (web client) | **Partial** | `web/src/api.ts` still calls `/api/files/uploads` | The deprecated protocol remains the only browser path. Migration to tus is the top Wave 1 item. |
| Content security / antivirus | Implemented, with stated limits | `internal/av`, `internal/worker/av.go`, migration `0027` | Hash-keyed verdicts, pending gate, all local write paths, admin rescan/release. No forensic quarantine namespace; external mounts are outside it. |
| Blob and tree layouts | Implemented | `internal/storage/blobstore`, `internal/storage/tree` | Tree versions remain non-restorable by design. |
| S3 backend | Partial | `internal/blob/s3` + tests | Tested against fake/moto; no real AWS/MinIO/Ceph run recorded. |
| External mounts | Partial | `internal/mount`, `internal/external` | WebDAV, FTP, SFTP wired. No SMB, no S3 mount, no content scanning of remote bytes. |
| ZIP download | Implemented | `internal/server/transfer.go` | Refuses a whole archive if any member is blocked. |
| Full-text search | Optional | `internal/search`, `contentreader.go` | Elasticsearch optional; name search without it. Pending/quarantined hits filtered. |
| Favorites, tags, comments, notifications | Implemented | `internal/store/social_*`, `notifications_*` | In-app; email templates remain narrow. |

## Sharing and identity

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Link/email/drop-box shares, password, expiry, caps, MIME/rate limits | Implemented | `internal/share`, `internal/server/shares.go` | Argon2id passwords, one-time codes, uniform 404. |
| Sharing policy engine | Implemented | `handleShareCreate`, `handleShareUpdate`, `sharePolicy` | Max/default expiry and require-password enforced on create and every PATCH shape, including clearing attempts. Existing rows are not retroactively rewritten. |
| User/group ACLs with independent bits | Implemented | `internal/authz`, `internal/server/aclmanage.go` | `read`, `create`, `overwrite`, `rename`, `delete`, `share`, `download`, `read_versions`, `manage_permissions`. |
| OIDC login, JIT provisioning, group roles | Implemented | `internal/auth` | PKCE, nonce, rotation tolerance. |
| WebDAV | Implemented | `internal/dav` | Class 1 + exclusive class 2 locks; `GET` now requires `download`. `REPORT` is 501. |
| Nextcloud desktop/mobile compatibility | Partial | `internal/nccompat`, `status.php`, OCS user/capabilities | Login flow v2 works; chunked upload v2 is absent, so clients upload one request per file. PROPFIND sync works (clients do not require `sync-collection`). |
| Team-owned spaces | Partial | `internal/server/spaces.go`, migration `0020` | API exists; root is creator-bound; no web UI; quota not enforced. |
| SCIM | Missing | config key only | OIDC JIT or admin action. |

## Operations and trust

| Capability | newCloud | Evidence | Notes |
| --- | --- | --- | --- |
| Hash-chained audit, signed anchors, offline verify | Implemented | `internal/audit`, `auditverify`, `cmd/newcloud audit` | Ahead of the three primary competitors on verifiability. |
| Fail-closed audited writes | Implemented | `store.ErrAuditUnavailable`, `writeStoreError` | Remote mounts now report an explicit failure after the fact (no intent journal yet). |
| Metrics, alerts, runbook, restore drill | Implemented | `internal/metrics`, `deploy/monitoring`, `cmd/newcloud drill` | Single-node; no validated RTO at 40 TiB. |
| HA / scale-out | Missing (deliberate) | single writer + lease | Deployment choice, not an architectural premise. |
| Import/migration | Missing | export only | Explicit gap. |
| Office, chat, calendar, app store | Deliberate non-goal | ADR-0001 | Revisit only by product decision. |

## Where newCloud is ahead (do not regress)

1. Cryptographically verifiable audit trail with external anchors and offline verification.
2. Fail-closed auditing; remote operations no longer report false success.
3. Content-security verdicts bound to immutable content hashes, with a read gate on every local
   route — stricter than Nextcloud's mutable fileid key and oCIS's per-upload event.
4. Split-origin content serving and share-link hardening (Argon2id, throttles, one-time codes,
   uniform 404, per-session download caps).
5. Two storage layouts behind one contract suite, including a tree layout that `ls`/`rsync` can
   inspect.
6. Single static binary, embedded migrations, no mandatory Redis or message queue.

## The honest gaps that matter competitively

1. **Browser still uses the deprecated upload protocol** while the server speaks tus.
2. **Team spaces are creator-bound and have no UI or enforced quota.**
3. **Nextcloud chunked upload v2** is the concrete client gap; `REPORT` is not.
4. **No import path** from Nextcloud or generic WebDAV.
5. **No SMB/S3 external mounts.**
6. **No DAST/real-backend validation** for S3 and no recorded real-client matrix.
7. **No engine-version re-evaluation** after antivirus signature updates.
