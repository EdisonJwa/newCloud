package store

// The Team Spaces adoption manifest, PostgreSQL reader (ADR-0019).
//
// The whole inventory is read inside ONE transaction opened `REPEATABLE READ READ ONLY`:
//
//   * READ ONLY makes a write a database error rather than a promise this file keeps by not
//     writing anything. It is the guarantee, not a convention.
//   * REPEATABLE READ makes every query see the same snapshot, which is what makes the numbers
//     agree with each other. Under the default isolation a concurrent upload between the node walk
//     and the version walk would produce a report whose byte totals and version counts describe
//     two different moments, and a reviewer would have to guess which one.
//
// The transaction is rolled back rather than committed: a read-only transaction has nothing to
// commit, and rolling back is the statement that this code did not write.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ ManifestSource = (*PG)(nil)

// SpacesManifest inventories every creator-bound space (see SpacesManifestReport).
func (s *PG) SpacesManifest(ctx context.Context) (SpacesManifestReport, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return SpacesManifestReport{}, fmt.Errorf("store: begin the manifest snapshot: %w", err)
	}
	// Rollback, not commit: there is nothing to commit, and this is what states it.
	defer tx.Rollback(ctx) //nolint:errcheck // a read-only rollback cannot lose data

	raw, err := readManifestRows(ctx, tx)
	if err != nil {
		return SpacesManifestReport{}, err
	}
	// The report is stamped from the DATABASE clock, not the process clock: the numbers describe
	// the database's snapshot, and a process in another timezone or with a drifting clock would
	// otherwise date it wrong.
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return SpacesManifestReport{}, fmt.Errorf("store: read the snapshot time: %w", err)
	}

	return analyseManifest(raw, "postgres", ManifestSnapshotRepeatableRead, false, now), nil
}

// readManifestRows reads the five tables the report needs, inside the caller's transaction.
func readManifestRows(ctx context.Context, tx pgx.Tx) (manifestRaw, error) {
	var raw manifestRaw

	// Every node. The whole tree rather than only the marked subtrees, because "what is inside a
	// space" is a parent-chain question and the chain runs through unmarked ancestors. The walk is
	// bounded in memory by the deployment's node count, which is the same cost the restore drill
	// and the search backfill already pay.
	const nodeQ = `SELECT id, parent_id, owner_id, owner_group_id, name, kind, size, trashed_at
		FROM nodes ORDER BY id`
	nrows, err := tx.Query(ctx, nodeQ)
	if err != nil {
		return raw, fmt.Errorf("store: read nodes for the manifest: %w", translate(err))
	}
	for nrows.Next() {
		var (
			n    manifestNode
			kind string
		)
		if err := nrows.Scan(&n.ID, &n.ParentID, &n.OwnerID, &n.OwnerGroupID, &n.Name, &kind,
			&n.Size, &n.TrashedAt); err != nil {
			nrows.Close()
			return raw, fmt.Errorf("store: scan a node for the manifest: %w", translate(err))
		}
		n.Kind = Kind(kind)
		raw.nodes = append(raw.nodes, n)
	}
	nrows.Close()
	if err := nrows.Err(); err != nil {
		return raw, translate(err)
	}

	// Index backing this report: every node is needed, and aol_entries is read in full for the same
	// reason (a grant above a root is only discoverable by walking up).
	const grantQ = `SELECT node_id, user_id, group_id, perms, inherit FROM acl_entries
		ORDER BY node_id, id`
	grows, err := tx.Query(ctx, grantQ)
	if err != nil {
		return raw, fmt.Errorf("store: read grants for the manifest: %w", translate(err))
	}
	for grows.Next() {
		var g manifestGrant
		if err := grows.Scan(&g.NodeID, &g.UserID, &g.GroupID, &g.Perms, &g.Inherit); err != nil {
			grows.Close()
			return raw, fmt.Errorf("store: scan a grant for the manifest: %w", translate(err))
		}
		raw.grants = append(raw.grants, g)
	}
	grows.Close()
	if err := grows.Err(); err != nil {
		return raw, translate(err)
	}

	// Shares WITHOUT token_hash or password_hash. The column list is the guarantee: a query that
	// never selects them cannot leak them into a file that gets emailed around.
	const shareQ = `SELECT id, node_id, owner_id, kind, permissions,
		    password_hash IS NOT NULL, max_downloads, download_count,
		    max_uploads, upload_count, expires_at, revoked_at
		FROM shares ORDER BY node_id, id`
	srows, err := tx.Query(ctx, shareQ)
	if err != nil {
		return raw, fmt.Errorf("store: read shares for the manifest: %w", translate(err))
	}
	for srows.Next() {
		var s manifestShare
		if err := srows.Scan(&s.ID, &s.NodeID, &s.OwnerID, &s.Kind, &s.Permissions,
			&s.HasPassword, &s.DownloadCap, &s.DownloadCount, &s.UploadCap, &s.UploadCount,
			&s.ExpiresAt, &s.RevokedAt); err != nil {
			srows.Close()
			return raw, fmt.Errorf("store: scan a share for the manifest: %w", translate(err))
		}
		raw.shares = append(raw.shares, s)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return raw, translate(err)
	}

	// Locks WITHOUT the token.
	const lockQ = `SELECT node_id, user_id, depth, timeout_sec, expires_at
		FROM lock_tokens ORDER BY node_id, created_at`
	lrows, err := tx.Query(ctx, lockQ)
	if err != nil {
		return raw, fmt.Errorf("store: read locks for the manifest: %w", translate(err))
	}
	for lrows.Next() {
		var l manifestLock
		if err := lrows.Scan(&l.NodeID, &l.UserID, &l.Depth, &l.TimeoutSec, &l.ExpiresAt); err != nil {
			lrows.Close()
			return raw, fmt.Errorf("store: scan a lock for the manifest: %w", translate(err))
		}
		raw.locks = append(raw.locks, l)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return raw, translate(err)
	}

	const versionQ = `SELECT node_id, version_no, size, created_by FROM versions
		ORDER BY node_id, version_no`
	vrows, err := tx.Query(ctx, versionQ)
	if err != nil {
		return raw, fmt.Errorf("store: read versions for the manifest: %w", translate(err))
	}
	for vrows.Next() {
		var v manifestVersion
		if err := vrows.Scan(&v.NodeID, &v.VersionNo, &v.Size, &v.CreatedBy); err != nil {
			vrows.Close()
			return raw, fmt.Errorf("store: scan a version for the manifest: %w", translate(err))
		}
		raw.versions = append(raw.versions, v)
	}
	vrows.Close()
	if err := vrows.Err(); err != nil {
		return raw, translate(err)
	}

	const groupQ = `SELECT id, name FROM groups ORDER BY id`
	grrows, err := tx.Query(ctx, groupQ)
	if err != nil {
		return raw, fmt.Errorf("store: read groups for the manifest: %w", translate(err))
	}
	for grrows.Next() {
		var g manifestGroup
		if err := grrows.Scan(&g.ID, &g.Name); err != nil {
			grrows.Close()
			return raw, fmt.Errorf("store: scan a group for the manifest: %w", translate(err))
		}
		raw.groups = append(raw.groups, g)
	}
	grrows.Close()
	if err := grrows.Err(); err != nil {
		return raw, translate(err)
	}

	return raw, nil
}

// manifestFromPool is a small adapter so a command holding only a pool can run the manifest
// without constructing a Store (which would also want an audit writer it does not need).
//
// It exists so the manifest command reads through the SAME code path the tests exercise, rather
// than a second copy of the queries that could drift from the first.
func ManifestFromPool(pool *pgxpool.Pool) ManifestSource {
	return manifestPool{pool: pool}
}

type manifestPool struct{ pool *pgxpool.Pool }

var _ ManifestSource = manifestPool{}

func (m manifestPool) SpacesManifest(ctx context.Context) (SpacesManifestReport, error) {
	// Reuse the PG implementation: the snapshot options, the column lists and the analysis are
	// defined once, and this adapter only supplies the pool.
	return (&PG{pool: m.pool}).SpacesManifest(ctx)
}
