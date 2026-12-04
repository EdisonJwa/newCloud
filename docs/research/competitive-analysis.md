# Competitive analysis — verified references, 2026-12-04

Purpose: replace marketing-level comparisons with implementation facts that can change a design
decision. Every claim carries a source. Items marked ❓ did not have a primary source in this pass.

The product position this analysis serves:

> An audit-first, identity-native, self-hosted file synchronization and sharing platform.

**Verification scope.** newCloud claims were checked against the source at `b5868d8` (2026-12-04;
HEAD moved from `78c069a` during this pass and the affected files were re-read at the new HEAD),
not against this repository's prose. Competitor claims are pinned to the release tags in §7 where a
tag exists; otherwise the upstream documentation page is named. `docs/guides/limitations.md` is used
only as a map to where the code lives, and every row it supports was re-checked in code.

**Markers.** Used in every cell of §0 so a reader can tell a shipped feature from a roadmap item:

| Marker | Meaning |
| --- | --- |
| ✅ native verified | Implemented in the product's own code and reachable through a normal deployment; verified at the pinned tag. |
| ◐ partial | Real but bounded: a subset of the job, an experimental path, or a server feature whose client half is missing. |
| 🔌 optional integration | Works, but only with an add-on, app, external service, or non-default component. |
| 💰 commercial-only | Documented as a paid-edition feature, or absent from the community source and offered only in the vendor's commercial edition. |
| ❓ unverified | No primary source established the claim in this pass, including cases where a feature could not be found in a service list, repository tree, or documentation set. The cell states what was checked; it is not proof of absence. |
| ✗ absent | Verified not implemented (or not offered in the edition/source checked), but not a stated non-goal — a gap, not a decision. |
| ⊘ deliberate non-goal | The vendor (or newCloud's ADRs) states it will not be built. |

## 0. Horizontal comparison matrix

Licensing boundary for reuse: **oCIS and OpenCloud are Apache-2.0**; **Nextcloud server is
AGPL-3.0-only** (desktop GPL-2.0-or-later, Android GPL-2.0, iOS GPL-3.0 + App Store exception);
**Seafile server is AGPL-3.0 with an OpenSSL exception**, Seahub Apache-2.0, Pro proprietary;
**Pydio Cells is AGPL-3.0**. newCloud is Apache-2.0. No Nextcloud, Seafile, or Pydio source was
copied into this tree; competitor behaviour below is cited from published source, tags, or docs.

| Capability | newCloud | Nextcloud | OpenCloud | oCIS | Seafile | Pydio Cells | Evidence |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Desktop/mobile client experience | ⊘ No first-party client (the ADR-0001 scope is the server plus a web app; client work is outside it). Access is WebDAV plus a Nextcloud bootstrap subset (`status.php`, OCS capabilities/user, login flow v2, `/remote.php/dav/files/<user>/`). | ✅ Desktop 35.0.5, Android 35.1.0, iOS 35.3.0 (checked 2026-12-04). | ✅ Desktop 5.0.0 (2026-12-02), Android and iOS apps. | ✅ Desktop App 7.1 (7.x supports Infinite Scale only), Android 4.7, iOS 12.7. | ✅ Desktop 9.0.22, Android 4.0.16, iOS 4.0.9, SeaDrive 3.0.18. | ◐ Android "light client"; Cells Sync desktop last release 0.9.4 (2023-02); no iOS app found. | NEW-0, NEW-3; NC-1, NC-14; OC-2, OC-4; OCIS-2, OCIS-3; SF-12; PY-2, PY-3 |
| Incremental and delta synchronization | ◐ PROPFIND Depth:1 with directory ETags aggregated over the subtree; `REPORT`/sync-collection answers `501` rather than an empty multistatus. | ◐ PROPFIND + ETag walk; the server does not implement `ISyncCollection`; chunked upload v2 is the upload path. | ◐ Reva `REPORT` implements search/filter only and answers `501` otherwise; space roots aggregate ETags. | ◐ Same Reva `REPORT` surface; space roots aggregate ETags. | ✅ Block-level delta sync: Rabin content-defined chunking and a block manager on a commit protocol. | ◐ Cells Sync advertises real-time propagation and client-side indexation; the desktop client is stale. | NEW-1; NC-13; OC-6; OCIS-7; SF-1; PY-2 |
| Files On-Demand | ✗ No client to host placeholders; a WebDAV mount is a network drive, not on-demand hydration. | ✅ Desktop VFS plugins: `cfapi` (Windows), `openvfs` (Linux), `suffix`/`xattr`; conflict UI ships with the client. | ✅ Desktop VFS through `cfapi`; `openvfs` (FUSE, Linux) is published but its README calls it experimental. | ✅ Desktop App 7.1 documents "Using the Virtual Filesystem". | ✅ SeaDrive 3.0: placeholder files, automatic download on open, explicit cache control. | ❓ No VFS/placeholder implementation was found in the `cells` or `cells-sync` trees checked. | NEW-0; NC-1; OC-2, OC-3; OCIS-2; SF-9; PY-1, PY-2 |
| File conflict resolution | ◐ Server refuses lost updates: stale `If-Match` → `412`, name-fold collision → `409`; no conflict copies and no merge. | ✅ Client writes a "(conflicted copy …)" file and offers a resolve dialog; both versions survive. | ✅ Desktop has sync-conflict handling and a conflict test (`testsyncconflict.cpp`). | ✅ Desktop docs have a "Manage Synchronisation Conflicts" page. | ✅ The losing version is renamed `SFConflict <email> <time>`; the first synced version wins. | ❓ No conflict-resolution logic was found in the sync code searched. | NEW-15; NC-1, NC-5; OC-2; OCIS-2; SF-2; PY-1 |
| Offline behavior | ✗ The web app has no service worker or PWA cache; it detects `offline` and refuses saves. OS WebDAV clients may cache on their own. | ✅ Desktop full/selective sync; mobile apps keep offline files. | ✅ Desktop sync; Android/iOS apps. | ✅ Desktop sync. | ✅ Desktop sync; SeaDrive local cache; mobile apps. | ◐ Cells Sync keeps local copies while it runs; the Android client is a light client. | NEW-0, NEW-14; NC-1; OC-2; OCIS-2; SF-9; PY-2 |
| Mobile automatic uploads | ✗ No mobile app. | ✅ Android `AutoUploadFragment`; the iOS app exists, but its camera-upload path was not re-verified in this pass. | ❓ Android/iOS apps exist, but no auto-upload code was found in either tree checked. | ✅ ownCloud Android camera-upload feature assets (app 4.7); iOS path not re-verified. | ✅ Android `MediaBackupUploader` and `MediaBackupScanner`. | ❓ No upload/auto-upload code was found in the Android client tree checked. | NEW-0; NC-11; OC-4; OCIS-3; SF-13; PY-3 |
| Network interruption recovery | ✅ tus 1.0.0 with durable staging, crash/restart recovery, out-of-order chunks, per-chunk checksum. | ✅ Chunked upload v2 with resume. | ✅ tus (acceptance tests for space and TUS uploads). | ✅ tusd (changelogs: "bump tusd", default tus config). | ✅ Block-level sync resumes against the same commit. | ❓ No resumable-upload path was found; multipart copy is the only multipart code seen. | NEW-2; NC-13; OC (acceptance); OCIS-11; SF-1; PY-1 |
| Independent storage namespaces (team spaces) | ◐ `POST/GET /api/spaces` plus a group grant; the root is creator-bound, quota is not per-space, and there is no web UI. | 🔌 Team Folders app (formerly Group Folders): quota and per-group/team permissions, but an app, not server core. | ✅ Project spaces: no owner, roles, per-space quota and trash. | ✅ Project spaces: no owner, roles, per-space quota and trash, syncable root ETag. | ✅ Libraries are the team unit, shared to users/groups with role permissions. | ✅ Workspaces/Cells with a datasource quota ACL. | NEW-4; NC-9; OC-5; OCIS-1; SF-10; PY-4 |
| External storage | ◐ WebDAV, FTP and SFTP mounts; no SMB and no S3 mount; no trash, versions or quota below a mount. | ✅ `files_external` app: SMB/CIFS, FTP/FTPS, SFTP, S3, WebDAV, OpenStack Swift, and more. | ❓ No external-storage feature found; PosixFS and S3 are primary backends, and a maintainer answer in discussion #965 says external storage and SMB are currently not on the roadmap. | ❓ Storage drivers only (PosixFS, S3); no external-storage feature found, and the SMB-backend issue was answered as not short-term. | ◐ S3, Ceph and Swift as primary storage backends; no SMB/SFTP mount feature found. | ◐ Datasources can be local, S3, Azure Blob or GCS; no SMB/SFTP mounts found. | NEW-5; NC-3; OC-10, OC-12; OCIS-8; SF-14; PY-4 |
| Enterprise identity (OIDC/SCIM) | ✅ OIDC (PKCE, nonce, JIT, group roles); ✗ no SCIM endpoint — `scim_token` is validated and then reported as unused. | 🔌 OIDC via the `user_oidc` app; 🔌 SCIM is an outbound `scim_client` app only; no SCIM server in server core. | ✅ OIDC (Libre Graph IDP) + LDAP `idm`; ❓ no SCIM service in the v9.2.0 service list. | ✅ OIDC (`idp` service) + LDAP `idm`; ❓ no SCIM service in the v8.2.4 service list. | ◐ LDAP/AD + OAuth documented; 💰 SAML 2.0 and advanced LDAP are Pro; ❓ no SCIM found. | ❓ OIDC/LDAP/SAML connectors are absent from the AGPL tree checked; the commercial edition was not inspected. | NEW-6; NC-2, NC-8; OC-1; OCIS-1; SF-11; PY-1 |
| Data migration/import | ⊘ No import path; `newcloud export` writes a verified tree plus a standalone manifest, one-way. | ◐ `occ files:scan` and external storage for ingest; `user_migration` app for NC→NC; no generic importer. | ❓ No import/migration command was found in the v9.2.0 tree. | ◐ `ocis migrate` migrates internal storage/share formats, not foreign data. | ◐ The "Data migration" docs cover storage-backend moves; no import from other products found. | ◐ Migration from Pydio 8 is offered on the vendor site; no generic importer verified. | NEW-7; NC-12; OC-1; OCIS-10; SF-14; PY-9 |
| Search and document processing | ◐ Built-in name/filter search; 🔌 Elasticsearch for content (text, Markdown, PDF only); no Office extraction and no OCR. | 🔌 `fulltextsearch` app + Elasticsearch/OpenSearch; built-in name search; previews. | ✅ Search service: bleve (default) or OpenSearch, metadata + content extraction, basic and Tika extractors. | ✅ Search service: metadata + content extraction, basic and Tika extractors. | 💰 Full-text search is Pro (SeaSearch/Elasticsearch); CE filename-search scope: ❓ unverified. | ✅ Bleve-based search with an optional `indexContent` setting; no OCR found. | NEW-8; NC-2; OC-8; OCIS-5; SF-6; PY-5 |
| Data protection and governance (retention, legal hold) | ◐ Trash and version retention windows (0 = keep forever) and `audit prune`; no legal hold. | 🔌 `files_retention` app (delete files after N days); ❓ no legal-hold app found. | ❓ The `policies` service is OPA authorization, not retention; no legal hold found. | ❓ Same OPA `policies` scope; no retention or legal hold found. | ◐ Library history/trash retention; audit logs are Pro; no legal hold found. | ❓ The policy engine covers ACLs and quota; no retention or legal hold found. | NEW-9; NC-7; OC-9; OCIS-12; SF-4; PY-1 |
| Audit integrity | ✅ Hash-chained events (versioned preimage), Ed25519-signed daily anchors, offline `audit verify`, fail-closed writes. | ◐ `admin_audit` writes lines to `audit.log` (file/syslog); no hash chain. | ◐ Audit service emits JSON or a human-readable line log to stdout/file; no chain. | ◐ Audit service emits log lines and must be started manually; no chain. | 💰 Pro audit logs (login, file access, file update, permission change) are rows in `seahub_db`; no chain. | ◐ Audit events go through the log pipeline; no chain found. | NEW-10; NC-6; OC-7; OCIS-4; SF-4; PY-7 |
| Encryption and key management | ◐ No E2EE and no content KMS; S3 SSE (`sse-s3` or `sse-kms`) is opt-in; mount credentials are AES-256-GCM. | ✅ Server-side encryption app (per-file keys, master-key modes, external mounts/team folders) plus client-side E2EE. | ❓ No content-encryption service was found; storage docs delegate protection to PosixFS/S3. | ❓ No content-encryption service was found; storage docs delegate protection to PosixFS/S3. | ✅ Encrypted libraries: client-side E2EE, password not stored on the server; file names are not encrypted. | ◐ Encryption handlers and a key-management proto exist in the AGPL tree; whether the feature is edition-gated is unverified. | NEW-11; NC-4; OC-12; OCIS-1; SF-3; PY-6 |
| Resource consumption | ✅ Single static Go binary + PostgreSQL; no Redis or message queue. Performance figures: ❓ unverified — no idle-memory or throughput number is published, and the benchmarks cover in-memory metadata only. | ◐ PHP-FPM + DB + Redis; Elasticsearch adds a separate heap. Single-node figure: ❓ unverified (no vendor number pinned). | ◐ Go services; docs publish an AV memory formula (max file × workers × 8–14) and bleve merge guidance. | ◐ Go microservices; ❓ no vendor single-node figure pinned. | ✅ Vendor minimum: 2 GB RAM / 2 cores for CE; 4 GB / 4 cores for Pro. | ◐ Go binary + MySQL/PostgreSQL + index; ❓ no vendor minimum pinned. | NEW-12; NC-15; OC-8, OC-11; OCIS (docs); SF-7; PY-1 |
| Deployment complexity | ✅ One binary + PostgreSQL; embedded migrations. The cost is two origins and a manually set application-role password. | ◐ Web server + PHP-FPM + DB + Redis + cron + apps. | ◐ Single `opencloud server` or compose, plus an IdP and shared storage for HA. | ◐ Single binary or compose; many services, an IdP, and shared storage for HA. | ◐ Seafile/Seahub/SeafEvents + DB + Redis + reverse proxy. | ◐ `cells start` + DB, but the service topology (etcd, NATS, XDS) is large. | NEW-13; NC-15; OC-1; OCIS-9; SF-7; PY-8 |
| High availability | ⊘ Single writer enforced by a PostgreSQL advisory lease; multi-region active-active is a declared non-goal. | ✅ Multiple app servers + shared storage + Redis sessions/locking + load balancer. | ◐ Microservice split supports scale-out; documented, but no multi-node run was verified here. | ◐ Availability/scalability docs cover distributed forms; no multi-node run was verified here. | 💰 Cluster/Kubernetes deployment is Pro; CE is single node. | ◐ Helm charts ship etcd/NATS; the HA claim was not independently verified. | NEW-13; NC-10; OC-1; OCIS-9; SF-8; PY-8 |
| PQC readiness | ◐ Hybrid ML-KEM is offered by default by the runtime: Go 1.27 (the project's floor) offers `X25519MLKEM768` on outbound TLS, the SFTP client's SSH library prefers `mlkem768x25519-sha256`, and Caddy 2.10+ negotiates `x25519mlkem768` inbound. Authentication stays classical (RSA/ECDSA certs), audit anchors are a single Ed25519 key with no rotation, no PQC policy or config exists, and the binary cannot attest the negotiated group. | ❓ No product-level PQC claim was found in the server docs checked; TLS is the web server's. | ❓ No product-level PQC claim found; a Go-based deployment may inherit hybrid KEX from the runtime. | ❓ No product-level PQC claim found; same runtime caveat. | ❓ No PQC claim found. | ❓ No PQC claim found; a Go-based deployment may inherit hybrid KEX from the runtime. | PQC-1, PQC-2; no PQC material found in the competitor docs/source checked |

## 1. Antivirus / content-security lifecycle

| Product | Scan moment | Read gating | Oversize | Scanner failure | Quarantine | Verdict key |
| --- | --- | --- | --- | --- | --- | --- |
| Nextcloud `files_antivirus` | Inline wrapper around the write stream; verdict at stream close | File is unlinked before the final rename | Splits at `av_stream_max_length`; `av_max_file_size` skips | `av_block_unreachable` default **true**; `av_block_unscannable` default **false** | **None** — unlink with trash paused | `fileid` + `check_time` (not content) |
| oCIS | Async postprocessing event; re-downloads the file | **Yes** — `processing` state hides it | Skip → reported clean (fail-open) | Retry, then `abort` | `abort` leaves it in `storage/users/uploads` | Per upload, no cache |
| OpenCloud | Same as oCIS | **Yes** | `skip` or `truncate` (`Range: bytes=0-N-1`) | Retry/abort | Same uploads area | Per upload |
| Seafile | Background, per-commit diff | No | `scan_size_limit` (20 MB) + extension skip-list, silently skipped | Retries the batch | No — DB row, admin deletes | `file_id` (content hash) + `commit_id` |
| **newCloud (after this change)** | Async job enqueued in the publish transaction | **Yes** — `423` pending/skipped, `409` infected | Recorded `skipped`/`too_large`, never partially scanned | `error`, retried; denied under default posture | Hash verdict blocks all references; node also trashed for UX | SHA-256 of content |

Sources:
- Nextcloud wrapper and outcome: <https://github.com/nextcloud/files_antivirus/blob/master/lib/AvirWrapper.php>,
  <https://github.com/nextcloud/files_antivirus/blob/master/lib/AppInfo/ConfigLexicon.php>,
  <https://github.com/nextcloud/files_antivirus/blob/master/lib/Scanner/ScannerBase.php>
- oCIS postprocessing gate: <https://github.com/owncloud/ocis/blob/master/services/postprocessing/README.md>,
  <https://github.com/owncloud/ocis/blob/master/services/antivirus/pkg/service/service.go>
- OpenCloud sizes: <https://github.com/opencloud-eu/opencloud/blob/main/services/antivirus/pkg/service/service.go>
- Seafile scanner: <https://github.com/haiwen/seafevents/tree/master/virus_scanner>
- clamd INSTREAM limit reply: <https://docs.clamav.net/manual/Usage/ClamdProtocol.html>,
  <https://github.com/Cisco-Talos/clamav/blob/main/clamd/server-th.c>

**Design conclusions taken:** (1) a pending-state read gate is the pattern that actually closes the
window; (2) the verdict must be content-addressed, as Seafile does — Nextcloud's fileid key is
mutable and its mtime comparison is client-controllable; (3) never report a prefix scan as clean;
(4) quarantine should be a state, not a delete — newCloud's remaining gap is the forensic
namespace, not the read isolation.

## 2. Official Nextcloud clients

- Current stable as of 2026-12-04: desktop 35.0.5, Android 35.1.0, iOS 35.3.0
  (<https://github.com/nextcloud/desktop/releases>, <https://github.com/nextcloud/android/releases>,
  <https://github.com/nextcloud/ios/releases>).
- The desktop client requires `status.php`, then reads capabilities from
  `ocs/v1.php/cloud/capabilities`, then `/ocs/v1.php/cloud/user`
  (<https://github.com/nextcloud/desktop/blob/master/src/gui/connectionvalidator.cpp>).
  Capability failure is tolerated, but chunked upload v2 stays off.
- **File sync uses PROPFIND + ETags, not `sync-collection`.** Nextcloud's own DAV directory does not
  implement `ISyncCollection`; `REPORT` serves file search only
  (<https://github.com/nextcloud/server/blob/master/apps/dav/lib/Connector/Sabre/Directory.php>).
  newCloud's missing `REPORT` is therefore **not** the desktop-sync blocker the 2026-10 matrix
  implied. OpenCloud and oCIS are in the same position: their shared Reva `REPORT` handler
  implements `search-files`/`filter-files` and answers `501` for everything else
  (`owncloud/reva@186771d6ab3d`, `opencloud-eu/reva@v3.0.1`,
  `internal/http/services/owncloud/ocdav/report.go`).
- The real gap is **chunked upload v2**: `MKCOL /remote.php/dav/uploads/<user>/<uuid>`, numbered
  `PUT` chunks (5 MB–5 GB, 1–10000), final `MOVE` to `/.file` with `OC-Total-Length` and optional
  `X-OC-Mtime`
  (<https://docs.nextcloud.com/server/stable/developer_manual/client_apis/WebDAV/chunking.html>,
  <https://github.com/nextcloud/server/blob/master/apps/dav/lib/Upload/ChunkingV2Plugin.php>).
- Login Flow v2 remains the credential handshake
  (<https://docs.nextcloud.com/server/stable/developer_manual/client_apis/LoginFlow/index.html>).
- Virtual files are a desktop-client feature, implemented as plugins: `cfapi` (Windows), `openvfs`
  (non-Windows, optional), `suffix` and `xattr`
  (`nextcloud/desktop@v35.0.5`, `src/libsync/vfs/CMakeLists.txt`). The client also owns conflict
  resolution: it writes `name (conflicted copy YYYY-MM-DD HHMMSS).ext` and offers a resolve dialog
  (<https://docs.nextcloud.com/server/stable/user_manual/en/desktop/conflicts.html>,
  `src/gui/conflictsolver.cpp`).

## 3. tus

- Spec remains 1.0.0 (2016-03-25): <https://github.com/tus/tus-resumable-upload-protocol/blob/main/protocol.md>.
- `tus-js-client` is maintained (4.3.1 stable, 5.0.0 pre-release): browser-reload resume via
  `findPreviousUploads()`/`resumeFromPreviousUpload()`; server-restart resume depends on the server
  persisting upload state, which newCloud already does.
- Checksum extension: `Upload-Checksum`, `460 Checksum Mismatch`, offset must not advance.
- oCIS and OpenCloud also ship tus (oCIS changelogs `bump-tusd` and `change-default-config-tus`;
  OpenCloud acceptance features under `tests/acceptance/features/apiSpaces/tusUpload.feature`), so
  resumable upload is table stakes, not a differentiator.

## 4. Spaces

- oCIS/OpenCloud project spaces have **no owner**; membership roles (`manager|editor|viewer`) and a
  stable `storage-users-1$<uuid>` id replace ownership. Quota and trash are per space
  (<https://doc.owncloud.com/ocis/8.2/admin/architecture/architecture.html>,
  <https://docs.opencloud.eu/docs/dev/server/apis/http/graph/spaces/>).
- A project space survives its creator leaving; the last manager cannot leave
  (<https://github.com/owncloud/ocis/issues/2740>). A personal space is deleted with its user.
- This validates the target model in the brief: stable id, group ownership, per-space quota/trash,
  transferable management. newCloud's creator-bound space is the gap: `POST /api/spaces` grants the
  group and `SpacesFor` lists by membership, but the root lives under the creating account's tree
  (`internal/server/spaces.go`) and there is no per-space quota column; quota is per user
  (`internal/config/config.go`, `store.SetUserQuota`).

## 5. Sharing policy engines

- Nextcloud enforces expiration and forced passwords at create/update only; a daily job expires
  existing shares, but there is no retroactive policy backfill
  (<https://github.com/nextcloud/server/blob/master/lib/private/Share20/Manager.php>).
- OpenCloud enforces a password at create/update; a janitor revokes expired shares. No max/default
  expiry key was found (UNVERIFIED as a feature)
  (<https://github.com/opencloud-eu/opencloud/blob/main/services/sharing/pkg/config/config.go>).
- newCloud now enforces the cap on create and on every PATCH shape (extension **and** removal). A
  policy change still does not rewrite existing rows; that is a backlog item.

## 6. Licensing (correction)

| Project | License |
| --- | --- |
| Nextcloud server | AGPL-3.0-only |
| Nextcloud desktop | GPL-2.0-or-later |
| Nextcloud Android | GPL-2.0 (contributions AGPL-3.0-or-later) |
| Nextcloud iOS | GPL-3.0 with App Store exception |
| oCIS / OpenCloud / reva | **Apache-2.0** (not AGPL) |
| Seafile server | AGPL-3.0 + OpenSSL exception; Seahub Apache-2.0; Pro proprietary |
| Pydio Cells | AGPL-3.0-only; enterprise features proprietary |
| newCloud | Apache-2.0 |

newCloud is Apache-2.0. Behaviour, endpoints, and wire formats may be implemented from specs and
docs. Apache-2.0 code may be reused with attribution; GPL/AGPL code must not be copied into this
tree. Implement Nextcloud protocol support from the protocol documentation, not from its source.

## 7. Provenance for §0

Checked 2026-12-04. Tags are the upstream release tags; where a project does not tag releases in the
repository used, the documentation page is cited instead and the cell is marked accordingly.

**newCloud** — this repository at `b5868d8` (2026-12-04):
- NEW-0 `docs/adr/0001-scope-and-language.md` (product scope: server, WebDAV, web app; no client
  development is in scope).
- NEW-1 `internal/dav/dav.go` (REPORT → `501`), `internal/dav/propfind.go`,
  `internal/dav/etags_test.go` (directory ETag changes with a deep child).
- NEW-2 `internal/server/tus.go`, `internal/upload`, `docs/guides/limitations.md`
  ("Resumable uploads across restarts").
- NEW-3 `internal/nccompat/`, `docs/adr/0015-nextcloud-client-compatibility.md`.
- NEW-4 `internal/server/spaces.go`, `migrations/0020_space_owner_on_group_delete.sql`,
  `internal/store/store.go` (`SpacesFor`, `SetUserQuota`).
- NEW-5 `internal/mount`, `internal/external`, `docs/guides/limitations.md` ("External mounts").
- NEW-6 `internal/auth`, `internal/config/unused.go` (no SCIM endpoint).
- NEW-7 `cmd/newcloud/export.go`.
- NEW-8 `internal/search`, `internal/config/config.go` (`search.content_types`:
  `text`, `markdown`, `pdf`; Office extraction deliberately out).
- NEW-9 `internal/config/config.go` (`VersionRetentionDays`, `TrashRetentionDays`),
  `internal/store/auditprune.go`; no legal-hold symbol in `internal/` or `cmd/`.
- NEW-10 `internal/audit`, `internal/auditverify`, `cmd/newcloud/main.go` (Ed25519 anchors,
  `audit verify`).
- NEW-11 `internal/blob/s3/s3.go` (`sse-s3`, `sse-kms`), `internal/mount/secret.go` (AES-256-GCM),
  `docs/guides/limitations.md` ("No end-to-end encryption", "No application-managed encryption
  keys").
- NEW-12 `go.mod`, `cmd/newcloud/main.go`; no Redis or queue dependency.
- NEW-13 `internal/lease` (PostgreSQL advisory lease, fail-stop).
- NEW-14 `web/index.html` (no service-worker registration), `web/src/App.tsx` (offline banner).
- NEW-15 `internal/dav/dav_test.go` (stale `If-Match` → `412`), `internal/dav/dav.go:500`
  (`store.ErrConflict` → `409` for the name-fold collision).
- PQC-1 `docs/research/pqc/README.md` (findings: Go 1.27 offers `X25519MLKEM768` outbound, Caddy
  2.10+ negotiates `x25519mlkem768`, SFTP prefers `mlkem768x25519-sha256`; Ed25519 anchor key with no
  rotation; no PQC policy).
- PQC-2 `docs/research/pqc/cbom.md` (BOM-01 inbound TLS, BOM-02 SSH/SFTP, BOM-05 audit anchor
  signatures, with file:line references). PQC-1 and PQC-2 were written before `b5868d8`; their
  TLS/KEX and Ed25519 findings are used here, not their now-superseded SFTP host-key statement.

**Nextcloud** — server `master`/`v35.0.4` tree, desktop `v35.0.5`, clients as of 2026-12-04:
- NC-1 `nextcloud/desktop@v35.0.5` (`src/libsync/vfs/CMakeLists.txt`, `src/gui/conflictsolver.cpp`).
- NC-2 `nextcloud/server@master` `apps/` (`admin_audit`, `encryption`, `files_external`, `user_ldap`;
  no `scim` app), `apps/admin_audit/lib/AuditLogger.php`.
- NC-3 <https://docs.nextcloud.com/server/stable/admin_manual/configuration_files/external_storage_configuration_gui.html>
  (backends: Amazon S3, FTP/FTPS, Local, Nextcloud, OpenStack, SFTP, SMB/CIFS, WebDAV).
- NC-4 <https://docs.nextcloud.com/server/stable/admin_manual/configuration_files/encryption_configuration.html>
  (server-side encryption, key-management modes, external mounts/team folders, E2EE comparison).
- NC-5 <https://docs.nextcloud.com/server/stable/user_manual/en/desktop/conflicts.html>.
- NC-6 `nextcloud/server@master` `apps/admin_audit/lib/AuditLogger.php` (custom `audit.log` PSR
  logger).
- NC-7 `nextcloud/files_retention` (AGPL-3.0; "App to delete files after a specified amount of
  days"); no legal-hold repository found in the `nextcloud` org search.
- NC-8 `nextcloud/scim_client` (AGPL-3.0; "Use Nextcloud as an identity provider for external
  services using the SCIM standard" — outbound only).
- NC-9 `nextcloud/groupfolders` and <https://apps.nextcloud.com/apps/groupfolders> ("Team Folders
  (formerly Group Folders)"; quota and per-group/team permissions).
- NC-10 <https://docs.nextcloud.com/server/stable/admin_manual/configuration_server/caching_configuration.html>
  (Redis for sessions, distributed cache and transactional file locking across app servers);
  <https://portal.nextcloud.com/article/Scalability/Scaling-of-Nextcloud-Hub> (multi-machine
  reference architecture).
- NC-11 `nextcloud/android@master` (`AutoUploadFragment` instrumentation screenshots);
  `nextcloud/ios@master`.
- NC-12 `nextcloud/user_migration` (AGPL-3.0; account export/import between instances).
- NC-13 `nextcloud/server@master` `apps/dav/lib/Connector/Sabre/Directory.php` (no
  `ISyncCollection`), `apps/dav/lib/Upload/ChunkingV2Plugin.php`;
  <https://docs.nextcloud.com/server/stable/developer_manual/client_apis/WebDAV/chunking.html>.
- NC-14 release tags: desktop `v35.0.5` (2026-11-30), Android `35.1.0` (2026-11-18), iOS `35.3.0`
  (2026-12-01) via the GitHub releases API.
- NC-15 <https://docs.nextcloud.com/server/stable/admin_manual/installation/system_requirements.html>
  (PHP/DB/web-server components; no single-node memory figure was pinned).

**OpenCloud** — `opencloud-eu/opencloud@v9.2.0` (2026-11-17), desktop `v5.0.0` (2026-12-02):
- OC-1 `opencloud-eu/opencloud@v9.2.0` `services/` list (`audit`, `policies`, `search`,
  `storage-users`, `idm`, `idp`, …; no `scim` service), `go.mod` (`opencloud-eu/reva/v3 v3.0.1`).
- OC-2 `opencloud-eu/desktop@v5.0.0` (`src/plugins/vfs/cfapi`, `tests/testsyncconflict.cpp`).
- OC-3 <https://github.com/opencloud-eu/openvfs> (README: FUSE files-on-demand; "experimental").
- OC-4 `opencloud-eu/android` and `opencloud-eu/ios` READMEs (apps published; no auto-upload claim).
- OC-5 `opencloud-eu/opencloud@v9.2.0` `services/graph` (spaces API) and
  `opencloud-eu/reva@v3.0.1` spaces; the space model is inherited from the oCIS v8 service layout
  rather than independently re-verified against OpenCloud's documentation.
- OC-6 `opencloud-eu/reva@v3.0.1` `internal/http/services/owncloud/ocdav/report.go`
  (`search-files` → `501`; everything else → `501`).
- OC-7 `opencloud-eu/opencloud@v9.2.0` `services/audit/README.md` (stdout/file JSON or minimal
  log; no chain; audit service is not auto-started).
- OC-8 `services/search/README.md` (bleve default, OpenSearch optional, content extraction; memory
  guidance; "cannot be scaled").
- OC-9 `services/policies/README.md` (OPA/Rego authorization, not retention).
- OC-10 <https://github.com/orgs/opencloud-eu/discussions/965> (maintainer: external storage/SMB
  "currently not on the roadmap").
- OC-11 `services/antivirus/README.md` (memory = max file size × workers × 8–14).
- OC-12 <https://docs.opencloud.eu/docs/admin/configuration/storage/> (PosixFS and composed S3
  only).

**oCIS** — `owncloud/ocis@v8.2.4` (2026-11-26):
- OCIS-1 `owncloud/ocis@v8.2.4` `services/` list and `docs/services/*/configuration.md`;
  <https://doc.owncloud.com/ocis/8.2/admin/architecture/architecture.html> (spaces: no owner,
  roles, per-space quota/trash/syncable root ETag).
- OCIS-2 <https://doc.owncloud.com/desktop/7.1/> (Desktop App 7.x supports Infinite Scale only;
  "Using the Virtual Filesystem"; "Manage Synchronisation Conflicts").
- OCIS-3 <https://doc.owncloud.com/ocis/8.2/> navigation (Mobile App Android 4.7, iOS 12.7);
  `owncloud/android@master` camera-upload assets.
- OCIS-4 <https://doc.owncloud.com/ocis/8.2/admin/deployment/services/s-list/audit.html> (audit
  service logs events; not started automatically).
- OCIS-5 <https://doc.owncloud.com/ocis/8.2/admin/deployment/services/s-list/search.html> and
  <https://doc.owncloud.com/ocis/8.2/admin/conf-examples/search/configure-search.html>
  (metadata/content extraction, basic and Tika extractors).
- OCIS-6 `owncloud/ocis@v8.2.4` `services/antivirus`.
- OCIS-7 `owncloud/reva@186771d6ab3d` `internal/http/services/owncloud/ocdav/report.go`.
- OCIS-8 <https://github.com/owncloud/ocis/issues/2920> (SMB storage backend: "not on the short
  term roadmap").
- OCIS-9 <https://doc.owncloud.com/ocis/8.2/admin/availability_scaling/availability_scaling.html>
  (single-server vs distributed, HA forms, scalability).
- OCIS-10 `owncloud/ocis@v8.2.4` `ocis/pkg/command/migrate.go` (decomposedfs/share-manager
  migrations; no foreign-data import).
- OCIS-11 `owncloud/ocis@v8.2.4` changelog `5.0.0_2024-03-18/change-default-config-tus.md`,
  `6.3.0_2024-08-20/bump-tusd.md`.
- OCIS-12 `owncloud/ocis@v8.2.4` `docs/services/policies/configuration.md` (OPA authorization).

**Seafile** — server `haiwen/seafile-server@v14.0.11-server`, clients as of 2026-12-04:
- SF-1 `haiwen/seafile-server@v14.0.11-server` `common/cdc/rabin-checksum.c`,
  `common/block-mgr.c`, `fileserver/sync_api.go`.
- SF-2 <https://github.com/haiwen/seafile-user-manual/blob/master/en/syncing_client/file_conflicts.md>.
- SF-3 <https://github.com/haiwen/seafile-user-manual/blob/master/en/security_and_encryption/use_encrypted_libraries.md>.
- SF-4 `haiwen/seafile-admin-docs@master` `manual/administration/auditing.md` ("Access log and
  auditing (Pro)"; rows in `seahub_db`).
- SF-5 same repo, `manual/extension/virus_scan.md` (`./pro/pro.py virus_scan`; Pro).
- SF-6 same repo, `manual/config/details_about_file_search.md` (`index_office_pdf`, Elasticsearch
  credentials; Pro).
- SF-7 same repo, `manual/setup/system_requirements.md` (CE 2 GB/2 cores; Pro 4 GB/4 cores).
- SF-8 same repo, `manual/setup_binary/cluster_deployment.md`; manual nav marks Cluster and
  Kubernetes as Pro.
- SF-9 <https://github.com/haiwen/seafile-user-manual/blob/master/en/drive_client/drive_client_for_macos.md>
  (SeaDrive 3.0 placeholder/full-file states, cache control).
- SF-10 <https://github.com/haiwen/seafile-user-manual/blob/master/en/sharing_collaboration/sharing_files_and_folders.md>
  and `folder_permission.md`.
- SF-11 `haiwen/seafile-admin-docs@master` `manual/config/oauth.md`, `manual/config/saml2.md`
  (SAML 2.0 in Pro; LDAP basic/Pro split).
- SF-12 release tags: server `v14.0.11-server`, desktop `v9.0.22` (2026-10-12), Android `v4.0.16`
  (2026-11-13), iOS `v4.0.9` (2026-11-09), SeaDrive `v3.0.18` (2025-11-26).
- SF-13 `haiwen/seadroid@master` `MediaBackupUploader.java`, `MediaBackupScanner.java`.
- SF-14 `haiwen/seafile-admin-docs@master` storage-backend pages (S3, Ceph, OpenStack Swift,
  Multiple Storage Backends, Data migration).
- SF-15 same repo, "File permission management" (Pro license page) and folder-permission docs.

**Pydio Cells** — `pydio/cells@v4.4.18` (stable; v5.1.1 is published but the v5 README still says
"WORK IN PROGRESS"):
- PY-1 `pydio/cells@v4.4.18` `go.mod` (bleve, MySQL/PostgreSQL, minio), `data/source/objects`,
  `common/sync`, `common/nodes/encryption`; README.
- PY-2 `pydio/cells-sync` README (desktop sync, real-time propagation, selective folders, S3/local
  endpoints) and releases (latest `v0.9.4`, 2023-02-06).
- PY-3 `pydio/cells-android-app` README ("light client … basic features"; supports Cells v2–v5).
- PY-4 `pydio/cells@v4.4.18` `common/config/datasources.go` (S3, Azure, GCS, local).
- PY-5 same tree, `data/search/grpc/configs.go` (`indexContent`, basename/content analyzers);
  `data/search/dao/bleve`.
- PY-6 same tree, `common/nodes/encryption/handler-encryption.go`,
  `common/proto/encryption/cells-encryption.proto` (key export/import).
- PY-7 same tree, `common/nodes/events/handler-audit-events.go` (audit through `log.Auditer`).
- PY-8 same tree, `tools/kubernetes/cells/charts/etcd-*.tgz`, `nats-*.tgz`.
- PY-9 <https://pydio.com/> navigation ("Migration from Pydio 8"); `pydio/cells@v4.4.18`
  release `v4.4.18` (2026-10-06).

## 8. What this matrix does and does not establish

1. **Existence is not quality.** A ✅ means the capability is present and reachable at the pinned
   tag. It does not mean it is fast, complete, secure, or well supported. Seafile's block-level sync
   is a deeper sync engine than newCloud's ETag walk regardless of what either vendor says.
2. **"Designed for X" is not "verified to do X".** newCloud's single-writer lease, oCIS's
   microservice split, and OpenCloud's spaces are architecture decisions; this document checked the
   mechanism, not a production run at scale.
3. **newCloud's audit lead is a design claim with tests, not an external audit.** Hash chaining,
   Ed25519 anchors, and offline verification are implemented and pinned by tests
   (`internal/audit`, `internal/auditverify`, `cmd/newcloud audit`). No third party has reviewed the
   construction, and the anchor directory's credential separation remains an operator obligation.
4. **Absence of a repository hit is not proof of absence.** Cells marked ❓ had no primary source in
   this pass (service list, repository tree, or docs page). They are candidates for a follow-up, not
   claims that the competitor lacks the feature.
5. **Commercial editions were not inspected.** Seafile Pro and Pydio Enterprise are closed; 💰 marks
   what the vendor documents as paid, not a verified implementation.
6. **No competitive superiority follows from a cell.** The honest newCloud gaps are still: no
   first-party client, no files-on-demand, creator-bound spaces without per-space quota, no import
   path, no SMB/S3 mount, no legal hold, no E2EE, and a deliberate single-writer HA boundary.
