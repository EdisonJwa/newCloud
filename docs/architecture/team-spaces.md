# Team Spaces: architecture research (CS-06)

- **Status:** RESEARCH — the recommendations are recorded as ADR-0019, which is Proposed. The
  additive prototype described under "Implementation status" is implemented; no content is adopted
  and no request path reads it.
- **Date:** 2026-12-04
- **Depends on:** ADR-0004 (metadata store), ADR-0013 (operation consistency), ADR-0014 (mounts),
  ADR-0018 (content security), ADR-0019 (the decisions this research led to)
- **Backlog:** CS-06

## Implementation status

The direction recommended here is recorded as **[ADR-0019](../adr/0019-team-spaces.md)**, which is
where the decisions live. This document stays the research: it is not rewritten to match the ADR, and
the ADR does not restate this analysis.

What is committed (additive only: no existing table is altered and no legacy table references it):

| Piece | Where | State |
| --- | --- | --- |
| Typed namespace registry and prototype directory topology | `migrations/0029_team_spaces_namespaces.sql` | Applied by `migrate`; empty in every deployment |
| Registry contract and both backends | `internal/store/namespaces.go`, `namespaces_memory.go`, `namespaces_pg.go` | Verified on both backends in CI: `TestPGConformance/Namespaces` is required by the evidence gate (run `50034197492`) |
| Shared conformance cases | `internal/storetest/namespaces.go` | Same cases on both backends |
| Adoption manifest, read-only | `newcloud spaces manifest`; `internal/store/spacesmanifest*.go` | Verified on fixture data and against PostgreSQL 17 in CI's full-suite step (run `50034197492`); see below |

PostgreSQL evidence for these pieces, from the base run `50034197492`: the full-suite step runs
`go test -race -count=1 -p 1 ./...` with `TEST_DATABASE_URL` and `REQUIRE_INTEGRATION=1` against a
`postgres:17` service container, and `testPool` fails rather than skips there when the database is
missing, so the three PostgreSQL-only tests in `internal/store/namespace_pg_test.go` (migration
`0029` over existing data, the schema's structural rules under raw SQL, and the manifest's read-only
snapshot) execute and pass. `TestPGConformance/Namespaces` is additionally required by name in the
structured evidence gate ("16 required tests passed, no mandatory skips"). What that is not: none of
the three is in the gate's required list, so a renamed or deleted test would not fail it; and two of
them are outside its `-run` filter, so a skip inside them would not either.

Deliberately **not** done: no namespace column on `nodes`, no foreign key from `nodes`,
`acl_entries`, `shares` or `lock_tokens`, no membership table, no HTTP route, and no automatic
conversion of marked spaces. `NamespacesForAccount` answers for personal namespaces only, because
team visibility is a membership rule and no membership model exists yet. The migration sequence
below remains the plan; its step 1 is now an executable command rather than a procedure.

This document exists because the current "space" is a folder in somebody's tree. That is a real
feature (group grants, `owner_group_id`, discovery by membership), but it is **creator-bound**: if
the creating account is deleted, the space goes with it. Turning it into a first-class namespace is
a schema and lifecycle change, and the Project Owner's instruction is that no destructive migration
starts before an ADR is approved.

## What exists today (verified against the source)

| Property | Current behaviour | Evidence |
| --- | --- | --- |
| Creation | `POST /api/spaces` creates a directory under the **creator's root**, sets `owner_group_id`, grants the group an inheritable ACL, audits `space.create` | `internal/server/spaces.go` |
| Discovery | `GET /api/spaces` lists live nodes with `owner_group_id` where the caller is a member; `SpacesFor` backs it | `internal/store/group_pg.go`, conformance suite |
| Access | The group grant carries the same permissions to every member — including download, write, delete, rename, move, version read. A `viewer` group label does **not** produce a read-only space member | `internal/server/spaces_test.go` |
| Ownership | `nodes.owner_id` is a mandatory user FK; `nodes_root_uniq` allows one live root per owner, which is why a space root lives under a person | `migrations/0001_init.sql` |
| Group deletion | `nodes.owner_group_id` is `ON DELETE SET NULL`: the files survive as ordinary folders owned by the creator; membership and group ACL rows disappear | `migrations/0020_space_owner_on_group_delete.sql` |
| Creator deletion | The account is tombstoned and its **whole owned subtree is trashed**, including foreign-authored descendants; links, direct grants, credentials and locks are revoked | `internal/store/userdelete_pg.go` |
| Quota | PostgreSQL charges the **owner row** on upload and moves bytes from `used_bytes` to `trash_bytes` on trash; there is no per-space quota | `internal/store/pg.go` |
| DAV | `/dav/<username>/...` and `/remote.php/dav/files/<username>/...` resolve through the authenticated account's tree only | `internal/dav/dav.go` |

Consequence: a Team Space cannot outlive its creator, and a collaborator's account deletion can
trash files attributed to them inside a surviving owner's tree. Both are lifecycle defects for a
team feature, not authorization bugs.

## Requirements to resolve

1. Namespace identity that is not a user or a group.
2. Owner-independent lifecycle (archive, purge, custody transfer).
3. Last-manager handling without making offboarding impossible.
4. Quota accounting per space, independent of who uploaded.
5. Per-space trash and retention.
6. ACL semantics: space roles plus existing resource grants.
7. Cross-namespace operations (COPY as import; MOVE refused).
8. WebDAV addressing for desktop clients.
9. Audit scope by space at event time.
10. Non-destructive adoption of existing creator-bound spaces.
11. Future SCIM membership and future per-space encryption keys.

## Recommended design

1. **A typed namespace registry.** One table for namespaces with `kind ∈ {personal, team}`, a
   stable UUID, a mutable display name, and lifecycle state. A personal namespace references an
   account; a team namespace owns its tree. Exactly one live root node per namespace, and every
   node's parentage stays inside one namespace. The namespace UUID — not the creator's user id —
   becomes the address used by discovery, quota, audit and future key scope. Node ids stay stable.

2. **Custody is a space property, not an account property.** Team nodes reference the namespace,
   with creator/contributor ids kept only as provenance. Account deletion removes that account's
   grants, membership, credentials and locks and leaves team nodes and versions in place. Group
   deletion removes one access contribution, not the space.

3. **Explicit lifecycle states: active → archived → deletion-pending.** Archive is reversible and
   keeps storage references. Purge is a separate, privileged, policy-checked operation. A space is
   never deleted as a side effect of deleting a user or a group.

4. **Last-manager handling.** A voluntary change that would remove the last active manager is
   refused until a successor accepts. Forced deprovisioning (account deletion, group deletion) is
   allowed and leaves the space in a **managerless** state: reads continue for existing authorised
   principals, writes and delegation freeze, and purge pauses. An operator alert fires; audited
   manager reassignment is available and does not grant the operator content rights.

5. **Quota is charged to the destination namespace (logical live bytes).** Uploader and physical
   deduplication are irrelevant to the charge. Trash and versions are tracked as separate retained
   usage, and operation staging stays under the existing server-side budget. Check atomically at
   publish for new writes, overwrite deltas, restores and imports, across REST, DAV, resumable and
   tus paths. Trash moves charge to retained; purge releases it once. Lowering a quota below usage
   blocks growth and preserves existing content.

6. **Per-space trash and retention.** List deleted subtree roots per namespace; restore within the
   namespace under destination permission, name, lock and quota checks. Retention defaults are
   deployment policy with audited per-space overrides. Legal hold (CS-16) is a future policy gate
   over purge, version trimming and GC; it must be enforced end to end before any compliance claim.

7. **Space roles for governance, resource ACLs for content.** `viewer` = list/read/download;
   `editor` = + create/overwrite/rename/delete(soft); `manager` = + membership and policy within
   deployment limits. Restore, history, purge, audit and external sharing are explicit rights, not
   implied by manager. Content ACLs cannot elevate governance. Deployment administrators keep
   metadata and recovery authority without ambient content access. This is the fix for the current
   behaviour where every member can delete and download.

8. **Cross-namespace COPY is an import; MOVE across namespaces is refused.** COPY creates new
   destination node ids, applies destination permissions and quota, re-checks ADR-0013 staging and
   conditional publish, and honours ADR-0018 (permitted unscanned copies are enqueued). The source
   keeps its paths, versions, shares and trash. Cross-namespace overwrite is out of scope for the
   first release. MOVE across a boundary answers a clear conflict rather than "copy then delete".

9. **A dedicated DAV root: `/remote.php/dav/spaces/<space-id>/…`.** Existing personal roots stay
   untouched. The dedicated segment avoids colliding with a personal account literally named
   `spaces`. The web UI shows the canonical URL so a generic desktop client can mount it. Whether
   official Nextcloud clients auto-discover spaces is a separate compatibility decision with a
   real-client gate (CS-07/CS-14), not implied by the URL existing.

10. **Audit by the space affected at event time.** Stamp the canonical space id and namespace kind
    in the event payload at append time for content and governance operations, including denied
    attempts and background lifecycle actions. Cross-namespace operations record both sides with a
    shared operation id. Historical rows are not rewritten; attribution starts at cutover, and a
    scoped query joins on the stamped id rather than on current ancestry.

11. **Adopt existing spaces individually, never automatically.** A marker cannot tell the software
    who should manage the space, whether descendant grants should survive, whether an issuer-bound
    link is still in use, or how mixed-owner accounting should transfer. The migration is a
    manifest → review → approved conversion, one space at a time, with a restore rehearsal. Blob
    layout first; tree-layout conversion additionally needs ADR-0013's fences and byte verification
    and is not part of the first release.

## Rejected alternatives

| Alternative | Why rejected |
| --- | --- |
| Keep a personal folder and transfer it between managers | Keeps lifetime and accounting coupled to a user row; a personal path remains in team custody |
| Make the group the namespace | Couples lifecycle and quota to a mutable directory object that may serve several spaces and may be deleted for unrelated reasons |
| Synthetic login-less users | Adds fake accounts to quota, sessions, admin lists and audit; the existing design explicitly rejects this |
| Automatic manager promotion or operator content access | Either breaks offboarding or grants unreviewed standing read access to content |
| Reuse personal trash as space trash | Cannot enforce per-space retention, cannot survive creator deletion |
| A second permissions engine for spaces | Two engines disagree across REST, DAV, search and byte routes; extend `authz` instead |
| Reparent content across namespaces | Carries historical identity, grants and versions across a boundary; COPY-as-import is explicit and auditable |
| Put spaces under each user's DAV root | Alias, naming, lock and sync identity get duplicated per member |
| Infer historical audit by current ancestry | A later move or member departure misattributes old events |
| Convert all marked legacy spaces automatically | The marker does not contain the decisions the conversion needs |

## Migration risk

**High for blob-backed spaces; very high for tree-layout bytes.** The conversion touches
authorization, quota, audit attribution, background jobs and client addressing at once, and a
partial conversion is worse than none. The safe sequence is:

1. Read-only manifest on a consistent copy: live and trashed marked roots, nested/overlapping
   candidates, mixed contributors, usage by owner, blob references, inherited and direct grants,
   shares, locks, mounts, scan state and affected URLs.
2. Resolve exceptions per space (null markers after group deletion, issuer-bound links,
   unreconciled accounting, uncertain retention) before any conversion.
3. ADR + Project Owner approval, then a backup-and-restore rehearsal.
4. Convert one space at a time with writers fenced; publish namespace, access mapping, accounting
   transfer and audit event together.
5. Verify hashes, references, quotas, permissions, both client surfaces, audit correlation and a
   restore before releasing access.

## Acceptance criteria (if approved)

- Conformance on PostgreSQL and in-memory: one root per namespace, no cross-namespace parentage,
  rollback of metadata + audit + jobs, personal behaviour unchanged.
- Account, contributor and group deletion never delete or orphan team content; managerless state is
  reachable and recoverable; last-manager refusal is race-safe.
- Quota races across REST, DAV, resumable and COPY; overwrite deltas; trash/restore accounting;
  retained caps; purge idempotency.
- No listing, guessed id, search hit, thumbnail, version, share, redirect or DAV method leaks an
  unpublished, archived or unauthorised space.
- A real desktop client mounts the Team DAV URL: browse, upload, conditional overwrite, locks,
  rename, stable hrefs, and a permission change on the next request.
- Audit: event-time attribution, authorised export, cross-namespace redaction, audit-failure
  behaviour.
- Restore drill proves namespace rows and their content references survive.

## Decisions requiring the Project Owner

1. Approve the ADR and the release matrix (blob-first; generic desktop DAV; whether managed
   Nextcloud sync is a launch dependency).
2. Approve the governance matrix: active-manager requirement, managerless read and purge pause,
   recovery authority, audit viewer/export rights, administrator baselines.
3. Set quota and retention defaults, override authority, version/trash caps, and whether legal
   hold, external links or cross-namespace overwrite/MOVE are funded now.
4. Approve the migration policy for affected collaborators, old paths, group-role remapping and
   issuer-bound shares; authorise each production cutover after a copy-based rehearsal.

## Sources

- OpenCloud v9.2.0: Graph drive model and spaces API, project-trash retention, space roles,
  WebDAV space URL. Apache-2.0.
  <https://github.com/opencloud-eu/opencloud/blob/v9.2.0/services/graph/README.md>,
  <https://docs.opencloud.eu/docs/dev/server/apis/http/graph/spaces/>
- ownCloud Infinite Scale v7.0.0: Graph drive conversion, storage-users trash expiry, space
  architecture. Apache-2.0.
  <https://github.com/owncloud/ocis/blob/v7.0.0/services/graph/pkg/service/v0/drives.go>,
  <https://doc.owncloud.com/ocis/9.0/admin/architecture/architecture.html#spaces>
- Nextcloud Team Folders v20.1.0: admin-managed team folders projected into user trees.
  <https://github.com/nextcloud/groupfolders/blob/v20.1.0/README.md>
- Seafile: department libraries.
  <https://help.seafile.com/organization_management/daily_management/>

Upstream projects were read for behaviour, not copied; the licensing boundary in the program brief
is respected.
