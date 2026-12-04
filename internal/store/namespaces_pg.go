package store

// PostgreSQL implementation of NamespaceTx (ADR-0019 prototype).
//
// The structural rules are in the schema (migrations/0029): one live root per namespace is a
// partial unique index, same-namespace parentage is a composite foreign key, and "an account only
// on a personal namespace" is a CHECK. That is deliberate rather than lazy — a rule that only the
// Go code enforces is a rule a second writer can break, and the whole point of the registry is
// that its invariants hold for every writer.
//
// What the Go layer adds is the SENTINEL: a check violation is a specific error, a missing parent
// is a different one, and the shared conformance suite requires the two backends to agree on which.

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const namespaceColumns = `id, kind, display_name, state, personal_account_id, created_at, updated_at`

const namespaceDirColumns = `namespace_id, id, parent_id, name, trashed_at, created_at, modified_at`

func scanNamespace(row interface{ Scan(dest ...any) error }) (Namespace, error) {
	var (
		n    Namespace
		kind string
		st   string
	)
	if err := row.Scan(&n.ID, &kind, &n.DisplayName, &st, &n.PersonalAccountID,
		&n.CreatedAt, &n.UpdatedAt); err != nil {
		return Namespace{}, translate(err)
	}
	n.Kind = NamespaceKind(kind)
	n.State = NamespaceState(st)
	return n, nil
}

func scanNamespaceDir(row interface{ Scan(dest ...any) error }) (NamespaceDir, error) {
	var d NamespaceDir
	if err := row.Scan(&d.NamespaceID, &d.ID, &d.ParentID, &d.Name, &d.TrashedAt,
		&d.CreatedAt, &d.ModifiedAt); err != nil {
		return NamespaceDir{}, translate(err)
	}
	return d, nil
}

// CreateNamespace inserts the registry row and its root in one statement pair inside the caller's
// transaction. There is no separate "add root" step a caller could forget.
func (t *pgTx) CreateNamespace(ctx context.Context, n NewNamespace) (Namespace, NamespaceDir, error) {
	var empty NamespaceDir
	if err := validateNewNamespace(n); err != nil {
		return Namespace{}, empty, err
	}
	if n.ID == uuid.Nil {
		n.ID = newID()
	}

	const ins = `INSERT INTO namespaces (id, kind, display_name, state, personal_account_id)
		VALUES ($1, $2, $3, 'active', $4)
		RETURNING ` + namespaceColumns
	ns, err := scanNamespace(t.tx.QueryRow(ctx, ins, n.ID, string(n.Kind), n.DisplayName,
		n.PersonalAccountID))
	if err != nil {
		// A missing account is a foreign-key violation naming the account column, which
		// translate() deliberately does NOT map to ErrNotFound: the parent-name heuristic covers
		// parentage only, because a missing row a caller NAMED as a parent is an absence while any
		// other dangling reference is damage. Here it is genuinely an absence — the caller named an
		// account that does not exist — so it is mapped explicitly.
		if isMissingAccountReference(err) {
			return Namespace{}, empty, ErrNotFound
		}
		return Namespace{}, empty, err
	}

	// The root. It goes through the same statement as any directory so the partial unique index is
	// the only authority on "one live root": a second insert here would fail with the same
	// conflict a caller would get from CreateNamespaceDir.
	root, rerr := t.createNamespaceDirRow(ctx, NewNamespaceDir{NamespaceID: ns.ID})
	if rerr != nil {
		return Namespace{}, empty, rerr
	}
	return ns, root, nil
}

func (t *pgTx) NamespaceByID(ctx context.Context, id uuid.UUID) (Namespace, error) {
	const q = `SELECT ` + namespaceColumns + ` FROM namespaces WHERE id = $1`
	return scanNamespace(t.tx.QueryRow(ctx, q, id))
}

func (t *pgTx) NamespacesForAccount(ctx context.Context, accountID uuid.UUID) ([]Namespace, error) {
	// Personal only. A team namespace is entered through membership, which has no table yet; see
	// the interface comment for why returning them on the strength of "this account is somehow
	// involved" would be an access rule invented by a listing.
	const q = `SELECT ` + namespaceColumns + ` FROM namespaces
		WHERE kind = 'personal' AND personal_account_id = $1
		ORDER BY created_at, id`
	rows, err := t.tx.Query(ctx, q, accountID)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()

	var out []Namespace
	for rows.Next() {
		ns, serr := scanNamespace(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, ns)
	}
	return out, translate(rows.Err())
}

func (t *pgTx) SetNamespaceState(ctx context.Context, id uuid.UUID, state NamespaceState) (Namespace, error) {
	// Validated before the statement so an unknown state is ErrInvalidState from BOTH backends.
	// Left to the CHECK, PostgreSQL would answer a check violation, which translate() maps to
	// ErrInvalidName — and the two backends would then disagree on a sentinel.
	if !state.valid() {
		return Namespace{}, ErrInvalidState
	}
	const q = `UPDATE namespaces SET state = $2, updated_at = now() WHERE id = $1
		RETURNING ` + namespaceColumns
	return scanNamespace(t.tx.QueryRow(ctx, q, id, string(state)))
}

func (t *pgTx) NamespaceRoot(ctx context.Context, namespaceID uuid.UUID) (NamespaceDir, error) {
	const q = `SELECT ` + namespaceDirColumns + ` FROM namespace_dirs
		WHERE namespace_id = $1 AND parent_id IS NULL AND trashed_at IS NULL
		ORDER BY id LIMIT 1`
	return scanNamespaceDir(t.tx.QueryRow(ctx, q, namespaceID))
}

// CreateNamespaceDir creates one directory in a namespace.
func (t *pgTx) CreateNamespaceDir(ctx context.Context, d NewNamespaceDir) (NamespaceDir, error) {
	// The namespace must exist, and it must answer ErrNotFound when it does not — the same as the
	// in-memory backend, which looks the namespace up in its map.
	//
	// Without this, PostgreSQL would report a foreign-key violation on
	// namespace_dirs_namespace_id_fkey, and translate() deliberately leaves that as a wrapped
	// referential-integrity error (a dangling reference it does not recognise as parentage is
	// damage, not an absence). Two backends answering differently for the same input is exactly
	// what the shared suite exists to prevent.
	//
	// Existence is checked BEFORE the name, matching the in-memory backend: "that namespace does
	// not exist" is the more useful answer than "your name is bad" when both are true, and an
	// ordering that differs between backends is a divergence even when each answer is defensible
	// on its own.
	if _, err := t.NamespaceByID(ctx, d.NamespaceID); err != nil {
		return NamespaceDir{}, err
	}
	if err := validateNewNamespaceDir(d); err != nil {
		return NamespaceDir{}, err
	}
	return t.createNamespaceDirRow(ctx, d)
}

// createNamespaceDirRow is the unchecked insert, shared by CreateNamespace's root and the public
// method. The name rule is applied by the caller so CreateNamespace's empty-name root is legal
// without the public path losing its validation.
func (t *pgTx) createNamespaceDirRow(ctx context.Context, d NewNamespaceDir) (NamespaceDir, error) {
	// A trashed parent is not a parent. The composite FK proves the row exists in this namespace,
	// but it says nothing about trashed_at, so without this check PostgreSQL would accept a child
	// under a trashed directory while the in-memory backend answers ErrNotFound (found by the
	// shared suite on the first CI run with a database). FOR SHARE makes the check and the insert
	// atomic against a concurrent trash: the trash's UPDATE waits for this transaction to finish.
	if d.ParentID != nil {
		var one int
		err := t.tx.QueryRow(ctx,
			`SELECT 1 FROM namespace_dirs
			  WHERE namespace_id = $1 AND id = $2 AND trashed_at IS NULL
			  FOR SHARE`, d.NamespaceID, *d.ParentID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return NamespaceDir{}, ErrNotFound
		}
		if err != nil {
			return NamespaceDir{}, translate(err)
		}
	}
	// No ON CONFLICT: a second live root must FAIL, and the partial unique index is what says so.
	// A DO NOTHING here would turn the one-root rule into a silent no-op that returns no row, and
	// callers would then have to distinguish "created nothing" from "the namespace vanished".
	//
	// The errors this can raise are already the right sentinels through translate():
	//   * a second live root is a unique violation -> ErrConflict;
	//   * a parent in another namespace is a foreign-key violation on namespace_dirs_parent_fk,
	//     whose name contains "parent" -> ErrNotFound.
	const q = `INSERT INTO namespace_dirs (namespace_id, id, parent_id, name)
		VALUES ($1, COALESCE($2, gen_random_uuid()), $3, $4)
		RETURNING ` + namespaceDirColumns
	var id *uuid.UUID
	if d.ID != uuid.Nil {
		id = &d.ID
	}
	return scanNamespaceDir(t.tx.QueryRow(ctx, q, d.NamespaceID, id, d.ParentID, d.Name))
}

func (t *pgTx) TrashNamespaceDir(ctx context.Context, namespaceID, id uuid.UUID) error {
	// The subtree is marked by one recursive UPDATE rather than a query per level, and the walk is
	// scoped by namespace_id: a child in another namespace is not part of this subtree even if a
	// corrupted parent pointer claimed it was.
	//
	// Already-trashed rows are excluded so the answer is deterministic: a second trash finds
	// nothing to change and reports ErrNotFound, like Trash does for a node whose row is gone.
	const q = `
		WITH RECURSIVE subtree AS (
		    SELECT namespace_id, id FROM namespace_dirs
		    WHERE namespace_id = $1 AND id = $2 AND trashed_at IS NULL
		    UNION ALL
		    SELECT d.namespace_id, d.id
		    FROM namespace_dirs d JOIN subtree s
		      ON d.namespace_id = s.namespace_id AND d.parent_id = s.id
		    WHERE d.trashed_at IS NULL
		)
		UPDATE namespace_dirs d SET trashed_at = now(), modified_at = now()
		FROM subtree s
		WHERE d.namespace_id = s.namespace_id AND d.id = s.id
		RETURNING d.id`
	rows, err := t.tx.Query(ctx, q, namespaceID, id)
	if err != nil {
		return translate(err)
	}
	defer rows.Close()
	var changed int
	for rows.Next() {
		changed++
	}
	if err := rows.Err(); err != nil {
		return translate(err)
	}
	if changed == 0 {
		// Either the directory does not exist in this namespace or it was already trashed. Both
		// answer not-found, matching the memory backend, which is what keeps the suite meaningful.
		return ErrNotFound
	}
	return nil
}

// isMissingAccountReference reports whether err is a foreign-key violation on the personal
// account column.
//
// translate() intentionally leaves most foreign-key violations as a wrapped referential-integrity
// error, because a dangling reference is damage rather than an absence. This one is the exception:
// the caller named an account that does not exist, which is a legitimate 404-shaped answer.
func isMissingAccountReference(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	// The constraint is namespaces_personal_account_id_fkey; matching on the column name keeps this
	// correct if the constraint is renamed.
	return pgErr.Code == "23503" && strings.Contains(pgErr.ConstraintName, "personal_account")
}
