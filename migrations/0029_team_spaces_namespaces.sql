-- 0029_team_spaces_namespaces.sql — ADR-0019 prototype: a typed namespace registry and a
-- prototype directory topology that legacy readers cannot reach.
--
-- ADDITIVE ONLY. No existing table is altered, no existing row is rewritten, and nothing here is
-- read by any current request path. This is the "isolated registry" half of the ADR-0019 migration
-- plan: it lets the invariants be exercised by conformance tests before any content is adopted.
--
-- What is deliberately NOT here, and must not be added to this migration:
--
--   * No team roots in `nodes`. `nodes.owner_id` is a mandatory user FK, `nodes_root_uniq` allows
--     one live root per owner, `EnsureRoot` uses that index as an ON CONFLICT target, `AllRoots`
--     scans live parentless nodes, and authorization grants the stored owner full rights. A team
--     root in `nodes` would either need all four changed (a destructive migration) or would hand
--     full control of a team space to whichever account was written into owner_id.
--   * No foreign keys FROM legacy tables. A FK from `nodes` or `acl_entries` into `namespaces`
--     would require every writer of those tables to know about namespaces, which is the cutover,
--     not the prototype.
--   * No membership table. The registry does not decide who may enter a team namespace; that is
--     the roles implementation, and `store.NamespacesForAccount` answers only for personal
--     namespaces until it exists (see ADR-0019, "Governance").
--
-- The two tables are a namespace registry (`namespaces`) and a minimal directory topology
-- (`namespace_dirs`). Identity is (namespace_id, id), so a directory id is only meaningful inside
-- its namespace, and parentage is constrained to one namespace by a composite foreign key under
-- MATCH SIMPLE: a child's parent must be a row with the same namespace_id, while a NULL parent (a
-- root) is accepted without a referenced row because MATCH SIMPLE does not enforce a constraint
-- whose key contains a NULL.

BEGIN;

-- The registry. A namespace is addressed by its own stable UUID — never by a user or a group — and
-- the kind says which of the two lifecycle models applies.
CREATE TABLE IF NOT EXISTS namespaces (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind                text NOT NULL CHECK (kind IN ('personal', 'team')),
    -- octet_length, not char_length: the Go validator measures bytes (len()), and a schema that
    -- measured characters would accept a multi-byte name both backends must then disagree about.
    display_name        text NOT NULL
                        CHECK (octet_length(display_name) BETWEEN 1 AND 255),
    -- Lifecycle. `deletion-pending` is a decision, not a deletion: purge is a separate privileged
    -- operation, and a namespace is never deleted as a side effect of deleting a user or a group.
    state               text NOT NULL DEFAULT 'active'
                        CHECK (state IN ('active', 'archived', 'deletion-pending', 'managerless')),
    -- A personal namespace names the account whose content it holds. A team namespace owns its
    -- tree, so it must not name one: see the CHECK below. The column is nullable because a team
    -- namespace has no account, not because a personal one may omit it.
    personal_account_id uuid REFERENCES users (id),
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    -- Written as an EQUALITY rather than "not both set". The weaker form ("a team namespace may
    -- also have an account") is exactly the coupling this design exists to remove: a team space
    -- whose lifecycle is bound to one account is the creator-bound space the ADR is replacing.
    CONSTRAINT namespaces_personal_account_ck
        CHECK ((kind = 'personal') = (personal_account_id IS NOT NULL))
);

-- At most one personal namespace per account. Two personal namespaces for one account would make
-- "the user's root" ambiguous, and the migration manifest would have to guess which one is live.
CREATE UNIQUE INDEX IF NOT EXISTS namespaces_personal_account_uniq
    ON namespaces (personal_account_id) WHERE personal_account_id IS NOT NULL;

-- The operator and discovery listings filter on kind and state.
CREATE INDEX IF NOT EXISTS namespaces_kind_state_idx ON namespaces (kind, state);

-- The prototype topology: directories only. Files, versions, shares, locks and grants stay in the
-- legacy tables — this migration exists to prove namespace-scoped parentage and one live root per
-- namespace, not to duplicate the whole node model.
CREATE TABLE IF NOT EXISTS namespace_dirs (
    -- RESTRICT, not CASCADE: purging a namespace must be an explicit, ordered operation that
    -- removes its topology deliberately. A cascade here would make "delete one row" quietly delete
    -- a whole tree, which is the shape a purge is supposed to be audited for.
    namespace_id uuid NOT NULL REFERENCES namespaces (id) ON DELETE RESTRICT,
    id           uuid NOT NULL DEFAULT gen_random_uuid(),
    parent_id    uuid,
    -- Same shape as nodes.name: a root has an empty name, every other directory needs one.
    -- octet_length, not char_length: layout.ValidateSegment bounds a name at 255 BYTES, so a
    -- character count here would accept a multi-byte name the Go validator refuses, and the two
    -- backends would disagree about a name neither should allow.
    name         text NOT NULL DEFAULT '',
    trashed_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    modified_at  timestamptz NOT NULL DEFAULT now(),
    -- The identity of a directory is (namespace, id). Two namespaces may hold directories with the
    -- same UUID without those rows being the same thing.
    PRIMARY KEY (namespace_id, id),
    -- Same-namespace parentage, enforced by the database rather than by every writer.
    --
    -- MATCH SIMPLE (the default, written out because it is load-bearing): a composite FK with a
    -- NULL in any column is NOT enforced, so a root (parent_id NULL) needs no referenced row. A
    -- non-NULL parent must match a (namespace_id, id) pair, so a parent in a different namespace
    -- is a foreign-key violation rather than a cross-namespace tree.
    --
    -- The constraint name contains "parent" on purpose: store.translate maps a foreign-key
    -- violation naming a parent to ErrNotFound, because "there is no such parent here" is the
    -- honest answer to "create a child under a directory that belongs to another namespace".
    CONSTRAINT namespace_dirs_parent_fk
        FOREIGN KEY (namespace_id, parent_id)
        REFERENCES namespace_dirs (namespace_id, id)
        MATCH SIMPLE,
    CONSTRAINT namespace_dirs_name_ck CHECK (
        (parent_id IS NULL AND name = '') OR
        (parent_id IS NOT NULL AND octet_length(name) BETWEEN 1 AND 255)
    ),
    -- No NUL, no path separators, for the same reason nodes has the rule: a name is one path
    -- component by construction, which removes the traversal bug class at the schema.
    CONSTRAINT namespace_dirs_name_sep_ck CHECK (name !~ '[/\\]')
);

-- At most one LIVE root per namespace. Partial (trashed roots are excluded) so a space whose root
-- was trashed can be rebuilt, matching nodes_root_uniq's shape.
CREATE UNIQUE INDEX IF NOT EXISTS namespace_dirs_one_root
    ON namespace_dirs (namespace_id) WHERE parent_id IS NULL AND trashed_at IS NULL;

CREATE INDEX IF NOT EXISTS namespace_dirs_parent_idx
    ON namespace_dirs (namespace_id, parent_id) WHERE trashed_at IS NULL;

COMMIT;
