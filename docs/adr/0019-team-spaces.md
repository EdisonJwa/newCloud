# ADR-0019: Team Spaces as typed namespaces

- **Status:** Proposed — additive schema prototype implemented and tested on both metadata backends
  (`migration 0029`, `internal/store/namespaces*.go`, `internal/storetest/namespaces.go`). PostgreSQL
  execution is UNVERIFIED until `TEST_DATABASE_URL` runs in CI. No content is adopted, no legacy
  table references the registry, and no request path reads it. The governance, quota and cutover
  decisions listed under "Decisions requiring the Project Owner" are NOT taken here.
- **Date:** 2026-12-04
- **Depends on:** ADR-0003 (storage layouts), ADR-0004 (metadata store), ADR-0013 (operation
  consistency), ADR-0014 (mounts), ADR-0018 (content security)
- **Backlog:** CS-06. Research: `docs/architecture/team-spaces.md`.
- **Migration number:** `0029`. Registry: `namespaces`, `namespace_dirs`.

## Context

A "space" today is a folder in an account's tree with `nodes.owner_group_id` set and an inheritable
group grant. That is a real feature and it is **creator-bound**: the space's lifetime, quota and
authorization all resolve through one user row.

Four properties of the current schema make that structural rather than accidental:

1. `nodes.owner_id` is `NOT NULL REFERENCES users(id)`.
2. `nodes_root_uniq` permits one live parentless node per owner, and `EnsureRoot` uses it as an
   `ON CONFLICT` target.
3. `AllRoots` treats "live and parentless" as "a user's root".
4. `authz` gives the stored owner the full permission set.

Any team root placed in `nodes` therefore either requires all four paths to change — a destructive
migration — or hands control of a team space to whichever account is written into `owner_id`. So the
first committed step is a namespace identity that does **not** live in `nodes`, and the prototype in
this ADR exists to prove the two structural rules that make a team tree possible before any content
moves.

The observable defects being fixed are lifecycle defects, not authorization bugs: deleting the
creator trashes the whole owned subtree including foreign-authored descendants, and a group deletion
turns a space into an ordinary personal folder.

## Decision

### 1. A typed namespace registry

`namespaces` holds a stable UUID, `kind ∈ {personal, team}`, a mutable `display_name`, a lifecycle
`state`, and a `personal_account_id`.

- The **namespace UUID**, not a user id, is the address for discovery, quota, audit attribution and
  future key scope. Node ids stay stable.
- `personal_account_id` is permitted **only** for a personal namespace, expressed as an equality:
  `CHECK ((kind = 'personal') = (personal_account_id IS NOT NULL))`. The weaker "not both" form
  would allow a team namespace bound to an account, which is the coupling being removed.
- At most one personal namespace per account (`namespaces_personal_account_uniq`), so "the user's
  root" stays unambiguous.
- A team namespace owns its tree. It outlives every account and every group.

Implemented surface: `store.NamespaceTx` — `CreateNamespace` (registry row **and** root in one
transaction), `NamespaceByID`, `NamespacesForAccount`, `SetNamespaceState`, `NamespaceRoot`,
`CreateNamespaceDir`, `TrashNamespaceDir`.

### 2. Prototype topology: identity is `(namespace_id, id)`

`namespace_dirs` is a minimal directory topology, deliberately not a copy of the node model:

- `PRIMARY KEY (namespace_id, id)` — a directory id is meaningful only inside its namespace.
- `FOREIGN KEY (namespace_id, parent_id) REFERENCES namespace_dirs (namespace_id, id) MATCH SIMPLE`
  — a non-NULL parent must exist in the **same** namespace; a root (`parent_id IS NULL`) needs no
  referenced row, which is what MATCH SIMPLE gives and why it is written out explicitly.
- `namespace_dirs_one_root`, a partial unique index on `(namespace_id)` where the row is a live root
  — at most one live root per namespace; a trashed root frees the slot, matching `nodes_root_uniq`.
- Lifecycle/trash metadata: `trashed_at`, `created_at`, `modified_at`.

Files, versions, shares, locks and grants are **not** duplicated here. This migration proves
namespace-scoped parentage and one-root-per-namespace, nothing else.

### 3. Additive only, with no foreign keys from legacy tables

`0029` creates two tables and touches nothing else. Specifically it does **not**:

- put team roots (or any namespace column) in `nodes`;
- add a foreign key from `nodes`, `acl_entries`, `shares` or `lock_tokens` into `namespaces`.

A FK from a legacy table would oblige every existing writer of that table to know about namespaces,
which is the cutover, not the prototype. Adoption is a separate, reviewed, per-space step.

### 4. Governance

- **Lifecycle states:** `active → archived → deletion-pending`, plus `managerless`. Archive is
  reversible and keeps every storage reference. `deletion-pending` records that a purge has been
  *decided*; purge remains a separate privileged operation with its own checks. A namespace is never
  deleted as a side effect of deleting a user or a group.
- **Last manager:** counting distinct **effective active users** across direct membership and group
  membership — one person who is both must not count twice, and a disabled or deleted account must
  not count at all. A voluntary change that would remove the last effective manager is refused until
  a successor accepts. Recovery from that state is **serialised** (one operation at a time per
  namespace), so two simultaneous acceptance attempts cannot both observe a valid successor.
- **Managerless:** forced deprovisioning (account deletion, group deletion) is allowed and leaves the
  namespace `managerless`. Existing authorised principals keep reading; writes and delegation freeze;
  purge pauses; an operator alert fires. This is why the state exists: refusing the deprovisioning
  would make offboarding impossible, and auto-promoting a successor would be a governance decision
  taken by the software.
- **Administrator recovery:** an operator may reassign a manager and inspect metadata. The operator
  gets **no ambient content access** — recovery authority is over the namespace's governance rows,
  not over its files. Access to content requires a grant, audited like any other.
- **Content ACLs cannot elevate governance.** A grant on a file confers no membership, no policy
  authority and no purge right. Deployment administrators keep metadata and recovery authority only.

### 5. Quota, retention, trash

- Quota is charged to the **destination namespace** on logical live bytes. Uploader identity and
  physical deduplication are irrelevant to the charge.
- Trash and versions are separate **retained usage**, with their own caps. A move to the trash
  charges retained usage and releases logical usage; purge releases retained usage exactly once.
- The quota check runs atomically at publish for new writes, overwrite deltas, restores and imports,
  across REST, DAV, resumable and tus paths — the same statement that changes the row, per ADR-0013.
- Lowering a quota below current usage blocks growth and preserves content; it never deletes.
- Trash is **per namespace**. Restore happens inside the namespace and re-checks destination
  permission, name availability, locks and quota. Retention defaults are deployment policy with
  audited per-space overrides. Legal hold (CS-16) is a future gate over purge, version trimming and
  GC and must be enforced end to end before any compliance claim.

### 6. Roles

| Role | May |
| --- | --- |
| `viewer` | list, read, download |
| `editor` | + create, overwrite, rename, soft delete |
| `manager` | + membership and policy within deployment limits |

Restore, history, purge, audit export and external sharing are explicit rights, not implied by
`manager`. This is the fix for the current behaviour where every group member receives the same
permission bits, including delete and download.

### 7. Cross-namespace operations

- **COPY is an import.** It creates new destination node ids, applies destination permissions and
  quota, re-checks ADR-0013 staging and conditional publish, and honours ADR-0018 (unscanned content
  is enqueued for scanning at the destination). The source keeps its paths, versions, shares and
  trash.
- **MOVE across namespaces is refused** with a clear conflict, not "copy then delete".
- Cross-namespace overwrite is out of scope for the first release.

### 8. A dedicated DAV root

`/remote.php/dav/spaces/<space-id>/…`. Existing personal roots are untouched. The dedicated segment
avoids colliding with a personal account literally named `spaces`. The web UI shows the canonical URL
so a generic desktop client can mount it. Whether official Nextcloud clients auto-discover spaces is
a separate compatibility decision with a real-client gate (CS-07/CS-14), not implied by the URL
existing.

### 9. Audit attribution by event time

The canonical namespace id and namespace kind are stamped into the event payload **at append time**
for content and governance operations, including denied attempts and background lifecycle actions.

- Historical rows are not rewritten. Attribution starts at cutover.
- A scoped query joins on the stamped id, never on current ancestry — a later move or membership
  change must not rewrite history.
- A cross-namespace operation writes **correlated per-scope entries** sharing one operation id, each
  naming only its own side, so a reader scoped to one namespace cannot learn the other side's
  identity from the event. Redaction is a property of the entries, not of the reader's filter.

### 10. SCIM and future key scope

The namespace id is the natural future scope for per-space encryption keys and for SCIM group-to-role
mapping; both are named here so the registry's id is not replaced later by a second identifier. Neither
is implemented in this prototype.

### 11. Non-destructive adoption

Never automatic, never bulk:

1. **Manifest.** `newcloud spaces manifest` inventories existing creator-bound spaces
   (`nodes.owner_group_id`), live and trashed: nested/overlapping candidates, bytes by contributor,
   grants inside the subtree and inherited from above, issuer-bound shares, locks, versions, trash.
   It is read-only — a `REPEATABLE READ READ ONLY` transaction on PostgreSQL, a consistent copy under
   the store read lock in memory — and it omits share tokens, password hashes and lock tokens.
2. **Review.** Exceptions are resolved per space before any conversion: markers already cleared by
   group deletion (invisible to the manifest), issuer-bound links, unreconciled accounting, uncertain
   retention.
3. **Fencing and dry run.** Writers are fenced per space (ADR-0013), and a conversion is rehearsed
   against a restored copy.
4. **One space at a time.** Registry row, access mapping, accounting transfer and the audit event are
   published together.
5. **Verify.** Hashes, references, quotas, permissions, both client surfaces, audit correlation and a
   restore.
6. **Rollback and restore rehearsal.** Documented and exercised before any production cutover, which
   the Project Owner authorises individually.

The blob layout converts first. Tree-layout conversion additionally needs ADR-0013's fences and byte
verification and is not part of the first release.

## Alternatives

Rejected in the design research (`docs/architecture/team-spaces.md`), restated here so this record
stands alone:

| Alternative | Why rejected |
| --- | --- |
| Keep a personal folder and transfer it between managers | Keeps lifetime and accounting coupled to a user row; a personal path remains in team custody |
| Make the group the namespace | Couples lifecycle and quota to a mutable directory object that may serve several spaces and may be deleted for unrelated reasons |
| Synthetic login-less users | Adds fake accounts to quota, sessions, admin lists and audit; the existing design explicitly rejects this |
| Automatic manager promotion, or operator content access | Either breaks offboarding or grants unreviewed standing read access to content |
| Reuse personal trash as space trash | Cannot enforce per-space retention, cannot survive creator deletion |
| A second permissions engine for spaces | Two engines disagree across REST, DAV, search and byte routes; extend `authz` instead |
| Reparent content across namespaces | Carries historical identity, grants and versions across a boundary; COPY-as-import is explicit and auditable |
| Put spaces under each user's DAV root | Alias, naming, lock and sync identity get duplicated per member |
| Infer historical audit by current ancestry | A later move or member departure misattributes old events |
| Convert all marked legacy spaces automatically | The marker does not contain the decisions the conversion needs |

Rejected for **this** migration specifically:

| Alternative | Why rejected |
| --- | --- |
| Add `nodes.namespace_id` (nullable) now | It is a schema change to the table every read path touches, and until authorization, quota, trash, `EnsureRoot` and `AllRoots` understand it the column would be a claim the code does not honour. The registry can be proven without it. |
| A namespace membership table in 0029 | Membership carries the last-manager rule, role limits and audit semantics. Shipping a table with no decided rules would invite a writer to invent them. `NamespacesForAccount` therefore answers for personal namespaces only. |
| One table with `parent_namespace_id` instead of a composite FK | Two nullable columns cannot express "the parent is in this namespace" under MATCH SIMPLE; the composite key makes the cross-namespace case a constraint violation rather than an application rule. |
| Encode the transition graph in `SetNamespaceState` | Which states a manager may set and which need an operator is a governance decision. A guess here would turn the later decision into a migration instead of a rule. |
| A trigger-based manifest view | A view over mutable tables answers a different question on every read; the manifest's value is that all its numbers describe one snapshot. |

## Consequences

- Two new tables and additive indexes; no change to any existing table or row. `0029` applies to a
  database holding representative 0028-era data and the row counts of `nodes`, `shares`,
  `acl_entries`, `versions` and `audit.events` are unchanged (`TestPGMigration0029UpgradesWithExistingData`).
- `store.Tx` grows `NamespaceTx`. The shared conformance suite covers every method, so the coverage
  ratchet stays green and both backends are held to the same structural answers.
- The invariant enforcement is duplicated on purpose: the schema refuses an illegal write from any
  writer, and each backend returns the same sentinel so a handler cannot tell which backend it is on.
  Where two refusals could both apply (a missing namespace AND an illegal name) the order is fixed —
  the missing namespace answers first — because an ordering difference between backends is a
  divergence even when each answer is defensible alone.
- `NamespacesForAccount` returning no team namespaces is a **limitation, not a policy**: there is no
  membership table, and inventing an access rule in a listing is the defect this design replaces.
- The manifest cannot see a space whose group was deleted, because `owner_group_id` is already
  `NULL`. Those rows need operator knowledge; the report says so in its own notes rather than
  reporting a clean result.
- `newcloud drill` now counts `namespaces` and `namespace_dirs`, so a restore is proven to carry the
  registry rather than assumed to.
- The registry is not reachable from any HTTP surface. The first route that exposes it must answer
  the membership question in the same change.

## Evidence

Schema: `migrations/0029_team_spaces_namespaces.sql`.

Store: `internal/store/namespaces.go`, `namespaces_memory.go`, `namespaces_pg.go`;
manifest in `spacesmanifest.go`, `spacesmanifest_pg.go`, `spacesmanifest_memory.go`;
operator command `cmd/newcloud/spacesmanifest.go` (`newcloud spaces manifest`).

Shared conformance (both backends), `internal/storetest/namespaces.go`:

| Case | Property |
| --- | --- |
| `APersonalNamespaceNeedsARealAccount` | A personal namespace naming a nonexistent account is `ErrNotFound` on both backends |
| `ANamespaceIsCreatedWithItsRoot` | Creation is atomic and the root is readable back |
| `ATeamNamespaceCarriesNoAccount` | The account/kind equality holds in both directions |
| `ASecondLiveRootIsRefused` | One live root per namespace; a trashed root frees the slot |
| `AParentInAnotherNamespaceIsRefused` | Composite FK under MATCH SIMPLE; `(namespace, id)` identity |
| `AListingIsScopedToTheAccount` | No cross-account discovery; a team namespace is not listed |
| `LifecycleStatesRoundTripAndRefuseTheUnknown` | All four states persist; unknown is `ErrInvalidState` |
| `ARolledBackCreationLeavesNothingBehind` | Namespace + root roll back together; the id is reusable |
| `ADirectoryInAMissingNamespaceIsRefused` | A directory in a nonexistent namespace is `ErrNotFound` on both backends, not a wrapped FK error on one |
| `ADirectoryNameIsValidatedAndTheSubtreeTrashes` | Name rules; recursive trash; trashed parent refuses children |

Manifest, on fixture data: `TestSpacesManifestInventoriesACreatorBoundSpace`,
`TestSpacesManifestOmitsCredentialMaterial`, `TestSpacesManifestNeverWrites`.
CLI boundary: `TestSpacesManifestCommandWritesASelfLabellingReport`,
`TestSpacesManifestCommandRefusesAnUnknownSubcommand`.

PostgreSQL-only: `TestPGNamespaceManifestIsAReadOnlyRepeatableReadSnapshot`,
`TestPGNamespaceSchemaEnforcesTheStructuralRules`, `TestPGMigration0029UpgradesWithExistingData`.
Static, database-free: `TestTeamSpacesMigrationIsAdditive` (the migration alters no existing table,
adds no reference into a legacy table, creates exactly the two registry tables, and keeps every
structural rule in the schema).

Outstanding verification: PostgreSQL execution of migration `0029`, `namespaces_pg.go` and the
manifest's snapshot. These are release blockers for the prototype claim, not for serving traffic —
nothing on a request path reads the registry.

## Decisions requiring the Project Owner

1. Approve the ADR and the release matrix: blob-first conversion, generic desktop DAV, and whether
   managed Nextcloud sync is a launch dependency.
2. Approve the governance matrix: the active-manager requirement, managerless read and purge pause,
   operator recovery authority, audit viewer/export rights, and the administrator baseline.
3. Set quota and retention defaults, override authority, version and trash caps, and whether legal
   hold, external links or cross-namespace overwrite/MOVE are funded now.
4. Approve the adoption policy for affected collaborators, old paths, group-role remapping and
   issuer-bound shares; authorise each production cutover after a copy-based rehearsal.
