package store

import (
	"context"
	"fmt"
)

// BlobScan returns the verdict recorded for a content address.
func (t *memTx) BlobScan(ctx context.Context, hash [32]byte) (ScanRecord, error) {
	rec, ok := t.m.scans[hash]
	if !ok {
		return ScanRecord{}, ErrNotFound
	}
	rec.Hash = hash
	return rec, nil
}

// SetBlobScan records a verdict, applying the monotonicity rules documented on ScanTx.
func (t *memTx) SetBlobScan(ctx context.Context, rec ScanRecord) error {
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
	if cur, ok := t.m.scans[rec.Hash]; ok && !rec.Override {
		// Infected first: a detection outranks a pass, so clean -> infected must be allowed while
		// infected -> anything else is refused. The clean rule then blocks a pending/error retry
		// from reopening a completed scan.
		if cur.State == ScanInfected && rec.State != ScanInfected {
			return nil
		}
		if cur.State == ScanClean && rec.State != ScanClean && rec.State != ScanInfected {
			return nil
		}
	}
	rec.Override = false
	rec.UpdatedAt = t.m.now()
	t.m.scans[rec.Hash] = rec
	return nil
}

// ResetBlobScan returns a verdict to pending for an administrative re-scan. A detection is
// refused: resetting it would be a release without the audit row and the operator's reason.
func (t *memTx) ResetBlobScan(ctx context.Context, hash [32]byte) (bool, error) {
	cur, ok := t.m.scans[hash]
	if !ok {
		return false, nil
	}
	if cur.State == ScanInfected {
		return false, ErrScanInfected
	}
	rec := ScanRecord{
		Hash: hash, Size: cur.Size, State: ScanPending, Engine: "admin-rescan",
		// Override so the monotonicity guard cannot swallow the reset of a clean row; the reset
		// itself is the administrative decision, and the engine field records its origin.
		Override:  true,
		UpdatedAt: t.m.now(),
	}
	t.m.scans[hash] = rec
	return true, nil
}

// ScanCounts reports the number of content addresses per state.
func (t *memTx) ScanCounts(ctx context.Context) (map[ScanState]int64, error) {
	out := map[ScanState]int64{}
	for _, rec := range t.m.scans {
		out[rec.State]++
	}
	return out, nil
}
