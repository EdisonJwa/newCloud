package store

// PostgreSQL implementation of the mount surface (ADR-0014).
//
// The queries are small on purpose: a mount row is a pointer, not a tree, and every
// operation here is a primary-key or unique-key lookup. The one statement with any
// subtlety is DeleteMount, which owns the pairing between the mount row and its
// mount-point node — see the comment there.

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

const mountColumns = `id, node_id, owner_id, name, scheme, endpoint, root_path, username,
	secret_enc, read_only, created_by, host_key, health_status, health_detail, health_at, created_at`

func scanMount(row interface {
	Scan(dest ...any) error
}) (Mount, error) {
	var m Mount
	err := row.Scan(&m.ID, &m.NodeID, &m.OwnerID, &m.Name, &m.Scheme, &m.Endpoint,
		&m.RootPath, &m.Username, &m.SecretEnc, &m.ReadOnly, &m.CreatedBy, &m.HostKey,
		&m.HealthStatus, &m.HealthDetail, &m.HealthAt, &m.CreatedAt)
	if err != nil {
		return Mount{}, translate(err)
	}
	return m, nil
}

func (t *pgTx) CreateMount(ctx context.Context, m NewMount) (Mount, error) {
	const q = `INSERT INTO mounts (id, node_id, owner_id, name, scheme, endpoint, root_path,
		username, secret_enc, read_only, created_by, host_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING ` + mountColumns
	return scanMount(t.tx.QueryRow(ctx, q, m.ID, m.NodeID, m.OwnerID, m.Name, m.Scheme,
		m.Endpoint, m.RootPath, m.Username, m.SecretEnc, m.ReadOnly, m.CreatedBy, m.HostKey))
}

func (t *pgTx) MountByNodeID(ctx context.Context, nodeID uuid.UUID) (Mount, error) {
	const q = `SELECT ` + mountColumns + ` FROM mounts WHERE node_id = $1`
	return scanMount(t.tx.QueryRow(ctx, q, nodeID))
}

func (t *pgTx) MountByID(ctx context.Context, id uuid.UUID) (Mount, error) {
	const q = `SELECT ` + mountColumns + ` FROM mounts WHERE id = $1`
	return scanMount(t.tx.QueryRow(ctx, q, id))
}

func (t *pgTx) MountsForOwner(ctx context.Context, ownerID uuid.UUID) ([]Mount, error) {
	rows, err := t.tx.Query(ctx,
		`SELECT `+mountColumns+` FROM mounts WHERE owner_id = $1 ORDER BY name`, ownerID)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	var out []Mount
	for rows.Next() {
		m, err := scanMount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, translate(rows.Err())
}

func (t *pgTx) AllMounts(ctx context.Context) ([]Mount, error) {
	rows, err := t.tx.Query(ctx,
		`SELECT `+mountColumns+` FROM mounts ORDER BY owner_id, name`)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	var out []Mount
	for rows.Next() {
		m, err := scanMount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, translate(rows.Err())
}

// DeleteMount removes the mount row and its mount-point node, hard, in the one transaction.
//
// The child guard is a CHECK-style refusal rather than a cascade: a mount point with live
// children cannot exist by construction (nothing below a mount point is stored), so hitting
// the guard means some other path created rows under a mount — exactly the drift this
// refuses to paper over. The pairing (both the mount id and the node id) is in the WHERE of
// both deletes, so a caller cannot name one mount and delete another's node.
func (t *pgTx) DeleteMount(ctx context.Context, id uuid.UUID) error {
	var nodeID uuid.UUID
	err := t.tx.QueryRow(ctx,
		`SELECT node_id FROM mounts WHERE id = $1 FOR UPDATE`, id).Scan(&nodeID)
	if err != nil {
		return translate(err)
	}
	// The mount row goes first: mounts.node_id references nodes(id) with NO ACTION, so
	// deleting the node while the row still points at it raises a foreign-key violation
	// that translate() reports as a referential-integrity fault rather than the no-op it
	// would be (2026-10-27 CI, TestPGConformance/Mounts). Both statements stay in this
	// transaction, so a refused node delete rolls the mount row back with it.
	tag, err := t.tx.Exec(ctx, `DELETE FROM mounts WHERE id = $1 AND node_id = $2`, id, nodeID)
	if err != nil {
		return translate(err)
	}
	if tag.RowsAffected() == 0 {
		// The pairing changed underneath the read. "Stop and look", not "delete something else".
		return ErrNotFound
	}
	// The mount point may still hold TRASHED children: trashing keeps parent_id, so those
	// rows reference the mount node and a plain delete would raise nodes_parent_id_fkey.
	// They are invisible to every listing and are part of what the mount owned, so the
	// subtree delete takes them. LIVE children are still a refusal — the check below names
	// them before anything is removed, and it is the same predicate as the guard above.
	var liveChildren bool
	if err := t.tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM nodes c WHERE c.parent_id = $1 AND c.trashed_at IS NULL)`,
		nodeID).Scan(&liveChildren); err != nil {
		return translate(err)
	}
	if liveChildren {
		// "Stop and look", not "delete something else"; the mount-row delete rolls back.
		return errors.New("mount node has live children; refusing to delete")
	}
	// One recursive statement for the whole (now all-trashed) subtree, the same shape
	// purgeSubtree uses: a per-level delete could stop half-way with a dangling parent.
	if _, err := t.tx.Exec(ctx, `
		WITH RECURSIVE subtree AS (
		    SELECT id FROM nodes WHERE id = $1
		    UNION ALL
		    SELECT n.id FROM nodes n JOIN subtree s ON n.parent_id = s.id
		)
		DELETE FROM nodes WHERE id IN (SELECT id FROM subtree)`, nodeID); err != nil {
		return translate(err)
	}
	return nil
}

func (t *pgTx) SetMountHostKey(ctx context.Context, id uuid.UUID, fingerprint string) error {
	tag, err := t.tx.Exec(ctx, `UPDATE mounts SET host_key = $2 WHERE id = $1`, id, fingerprint)
	if err != nil {
		return translate(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (t *pgTx) PinMountHostKey(ctx context.Context, id uuid.UUID, fingerprint string) error {
	tag, err := t.tx.Exec(ctx,
		`UPDATE mounts SET host_key = $2 WHERE id = $1 AND host_key = ''`, id, fingerprint)
	if err != nil {
		return translate(err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// Either the mount is gone or another connection pinned it first. Distinguishing them
	// matters: an idempotent retry with the same key must succeed, a different key is an
	// incident.
	var current string
	err = t.tx.QueryRow(ctx, `SELECT host_key FROM mounts WHERE id = $1`, id).Scan(&current)
	if err != nil {
		return translate(err)
	}
	if current == fingerprint {
		return nil
	}
	return ErrMountHostKeyConflict
}

func (t *pgTx) SetMountHealth(ctx context.Context, id uuid.UUID, status, detail string, at time.Time) error {
	_, err := t.tx.Exec(ctx,
		`UPDATE mounts SET health_status = $2, health_detail = $3, health_at = $4 WHERE id = $1`,
		id, status, detail, at)
	return translate(err)
}
