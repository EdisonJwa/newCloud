package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// BlobScan returns the verdict recorded for a content address.
func (t *pgTx) BlobScan(ctx context.Context, hash [32]byte) (ScanRecord, error) {
	const q = `SELECT size, state, signature, reason, scanned_bytes, complete, engine, updated_at
	           FROM content_scans WHERE sha256 = $1`
	var (
		rec   ScanRecord
		state string
	)
	err := t.tx.QueryRow(ctx, q, hash[:]).Scan(
		&rec.Size, &state, &rec.Signature, &rec.Reason,
		&rec.ScannedBytes, &rec.Complete, &rec.Engine, &rec.UpdatedAt)
	if err != nil {
		return ScanRecord{}, translate(err)
	}
	rec.Hash = hash
	rec.State = ScanState(state)
	return rec, nil
}

// SetBlobScan records a verdict, applying the monotonicity rules documented on ScanTx.
//
// The rules live in the ON CONFLICT predicate rather than in a read-then-write: two scan jobs for
// the same content can finish concurrently, and the one that saw a signature must win regardless
// of commit order.
func (t *pgTx) SetBlobScan(ctx context.Context, rec ScanRecord) error {
	switch rec.State {
	case ScanPending, ScanClean, ScanInfected, ScanSkipped, ScanError:
	default:
		return fmt.Errorf("store: invalid scan state %q", rec.State)
	}
	if rec.State == ScanClean && !rec.Complete {
		return fmt.Errorf("store: a clean verdict must be complete")
	}
	if rec.Hash == ([32]byte{}) {
		return fmt.Errorf("store: scan verdict without a content address")
	}
	const q = `INSERT INTO content_scans
	    (sha256, size, state, signature, reason, scanned_bytes, complete, engine, updated_at)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
	ON CONFLICT (sha256) DO UPDATE SET
	    size = EXCLUDED.size,
	    state = EXCLUDED.state,
	    signature = EXCLUDED.signature,
	    reason = EXCLUDED.reason,
	    scanned_bytes = EXCLUDED.scanned_bytes,
	    complete = EXCLUDED.complete,
	    engine = EXCLUDED.engine,
	    updated_at = now()
	WHERE $9::boolean
	   OR EXCLUDED.state = 'infected'
	   OR (content_scans.state <> 'infected'
	       AND (content_scans.state <> 'clean' OR EXCLUDED.state = 'clean'))`
	_, err := t.tx.Exec(ctx, q, rec.Hash[:], rec.Size, string(rec.State), rec.Signature,
		rec.Reason, rec.ScannedBytes, rec.Complete, rec.Engine, rec.Override)
	return translate(err)
}

// ResetBlobScan returns a verdict to pending for an administrative re-scan. A detection is
// refused in the statement itself, so two administrators acting at once cannot both pass a
// read-then-write check and launder one.
func (t *pgTx) ResetBlobScan(ctx context.Context, hash [32]byte) (bool, error) {
	const q = `UPDATE content_scans
	              SET state = 'pending', signature = '', reason = '', scanned_bytes = 0,
	                  complete = false, engine = 'admin-rescan', updated_at = now()
	            WHERE sha256 = $1 AND state <> 'infected'
	        RETURNING sha256`
	var got []byte
	err := t.tx.QueryRow(ctx, q, hash[:]).Scan(&got)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Either the hash has no row, or it is infected. Distinguishing them matters: "nothing
			// to reset" and "you must release it instead" are different answers.
			rec, gerr := t.BlobScan(ctx, hash)
			if errors.Is(gerr, ErrNotFound) {
				// No row. That is not a failure: content uploaded before scanning was enabled has
				// no verdict, and the rescan endpoint exists precisely to give it one. Returning
				// the not-found here would abort the caller's transaction and make the page fail
				// for the content that needs the scan most. The caller's next step
				// (EnqueueScan) inserts the pending row.
				return false, nil
			}
			if gerr != nil {
				return false, gerr
			}
			if rec.State == ScanInfected {
				return false, ErrScanInfected
			}
			return false, nil
		}
		return false, translate(err)
	}
	return true, nil
}

// ScanCounts reports the number of content addresses per state.
func (t *pgTx) ScanCounts(ctx context.Context) (map[ScanState]int64, error) {
	rows, err := t.tx.Query(ctx, `SELECT state, count(*) FROM content_scans GROUP BY state`)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	out := map[ScanState]int64{}
	for rows.Next() {
		var (
			state string
			n     int64
		)
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[ScanState(state)] = n
	}
	return out, rows.Err()
}
