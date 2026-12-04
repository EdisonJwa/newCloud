# Real-client acceptance: profiles and procedures (CS-14)

Status: **NOT STARTED as device acceptance.** Protocol-level compatibility is covered by the
Nextcloud compatibility suite; this document defines what a real client run must prove and how to
record it. Nothing here is claimed as executed.

Environment constraint: this workspace has no Windows/macOS/Linux desktop clients, mobile devices,
or a GUI browser session. Those cases are therefore **UNVERIFIED** and require the procedures below.

## Profiles

| Profile | Client | Minimum check | Automation |
| --- | --- | --- | --- |
| P1 | rclone (WebDAV) | list, upload, download, overwrite, move, delete, resume | scriptable: `rclone --webdav-url ...` against a test account |
| P2 | Generic WebDAV (cadaver/Explorer/Finder) | PROPFIND depth 0/1, PUT, GET, LOCK/UNLOCK, MOVE | Explorer/Finder manual; cadaver scriptable on Linux |
| P3 | Nextcloud Desktop 3.13+ (Linux) | login flow, full PROPFIND, single-request upload, conflict file, rename/move | Linux VM with a disposable account |
| P4 | Nextcloud Android/iOS | login, browse, auto-upload, conflict, share link open | physical device |
| P5 | Nextcloud Desktop (Windows/macOS) | same as P3 on the platform users run | VM/device |
| P6 | Browser (web client) | upload (legacy until CS-01 lands), download, preview, share creation, trash/restore | Playwright against a disposable deployment |

## What each run must record

- Client name and exact version; server commit hash; storage layout (blob/tree).
- The script or steps, with raw output; screenshots only as supplements, never as the sole evidence.
- For P3–P5: whether login flow v2 completed, whether capabilities were accepted, the upload method
  actually used (single PUT vs chunked), and the conflict-file name produced.
- For P4: whether camera upload ran in foreground/background and what the server received.
- Any `oc:fileid`, `oc:permissions`, ETag or `sync-collection` behaviour observed.
- Pass/fail per check, and every deviation from `docs/guides/nextcloud-clients.md`.

## Known boundaries to verify rather than assume

- Desktop clients sync with PROPFIND + ETags, not `sync-collection`; `REPORT` is 501.
- Chunked upload v2 is not implemented (CS-07); files above `limits.max_file_bytes` fail in the
  client, which is a protocol gap, not a bug report.
- The web client still uploads via the deprecated endpoint until CS-01 lands.
- A generic WebDAV mount of a Team Space URL (once CS-06 ships) is not the same as managed Nextcloud
  Team Spaces support.

## Acceptance

A profile is ACCEPTED only with a recorded run against a disposable deployment at a named commit.
Until then it stays UNVERIFIED, and no report may describe protocol tests as device acceptance.
