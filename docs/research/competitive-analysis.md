# Competitive analysis — verified references, 2026-12-04

Purpose: replace marketing-level comparisons with implementation facts that can change a design
decision. Every claim carries a source. Items marked UNVERIFIED did not have a primary source.

The product position this analysis serves:

> An audit-first, identity-native, self-hosted file synchronization and sharing platform.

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
  implied.
- The real gap is **chunked upload v2**: `MKCOL /remote.php/dav/uploads/<user>/<uuid>`, numbered
  `PUT` chunks (5 MB–5 GB, 1–10000), final `MOVE` to `/.file` with `OC-Total-Length` and optional
  `X-OC-Mtime`
  (<https://docs.nextcloud.com/server/stable/developer_manual/client_apis/WebDAV/chunking.html>,
  <https://github.com/nextcloud/server/blob/master/apps/dav/lib/Upload/ChunkingV2Plugin.php>).
- Login Flow v2 remains the credential handshake
  (<https://docs.nextcloud.com/server/stable/developer_manual/client_apis/LoginFlow/index.html>).

## 3. tus

- Spec remains 1.0.0 (2016-03-25): <https://github.com/tus/tus-resumable-upload-protocol/blob/main/protocol.md>.
- `tus-js-client` is maintained (4.3.1 stable, 5.0.0 pre-release): browser-reload resume via
  `findPreviousUploads()`/`resumeFromPreviousUpload()`; server-restart resume depends on the server
  persisting upload state, which newCloud already does.
- Checksum extension: `Upload-Checksum`, `460 Checksum Mismatch`, offset must not advance.

## 4. Spaces

- oCIS/OpenCloud project spaces have **no owner**; membership roles (`manager|editor|viewer`) and a
  stable `storage-users-1$<uuid>` id replace ownership. Quota and trash are per space
  (<https://doc.owncloud.com/ocis/8.2/admin/architecture/architecture.html>,
  <https://docs.opencloud.eu/docs/dev/server/apis/http/graph/spaces/>).
- A project space survives its creator leaving; the last manager cannot leave
  (<https://github.com/owncloud/ocis/issues/2740>). A personal space is deleted with its user.
- This validates the target model in the brief: stable id, group ownership, per-space quota/trash,
  transferable management. newCloud's creator-bound space is the gap.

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

newCloud is Apache-2.0. Behaviour, endpoints, and wire formats may be implemented from specs and
docs. Apache-2.0 code may be reused with attribution; GPL/AGPL code must not be copied into this
tree. Implement Nextcloud protocol support from the protocol documentation, not from its source.
