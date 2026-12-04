package store

import (
	"context"
	"errors"
	"time"
)

// ScanState is the content-security state of one content address.
//
// The vocabulary is closed on purpose. A bool "scanned" cannot express the difference between
// clean, infected, a scan that has not run yet, and a scan that was deliberately skipped — and
// conflating any of the last three with clean is how an unscanned file becomes readable.
type ScanState string

const (
	// ScanPending means a scan is queued and has not produced a verdict yet.
	ScanPending ScanState = "pending"
	// ScanClean means the scanner consumed the whole stream and found nothing.
	ScanClean ScanState = "clean"
	// ScanInfected means the scanner named a signature. Reads are refused for every node that
	// references this content, including versions and other owners who deduplicated onto it.
	ScanInfected ScanState = "infected"
	// ScanSkipped means the content was deliberately not scanned (too large, no scanner, no
	// readable bytes). It is NOT a pass; Reason says why.
	ScanSkipped ScanState = "skipped"
	// ScanError means the scan could not complete. It is retryable, and under a fail-closed
	// posture it reads as "not yet clean".
	ScanError ScanState = "error"
)

// ScanRecord is one content address's verdict and the evidence behind it.
type ScanRecord struct {
	Hash         [32]byte
	Size         int64
	State        ScanState
	Signature    string
	Reason       string
	ScannedBytes int64
	// Complete is true only when the scanner consumed every byte the record describes. A clean
	// state without it is refused by the schema.
	Complete bool
	// Engine names what produced the verdict (e.g. "clamd" or "admin-release"), so a later
	// investigation can tell a scanner pass from an operator override.
	Engine    string
	UpdatedAt time.Time
	// Override lets an administrator replace an infected verdict after a false-positive review.
	// It is a request flag, never stored: the persisted record still says who released it via
	// Engine.
	Override bool
}

// ScanTx is the content-verdict store.
//
// It is keyed by the SHA-256 rather than by node id because content, not the namespace entry, is
// what a scanner judges. That single choice covers deduplication (one scan covers every owner),
// versions (an old revision keeps its verdict), and the overwrite race (a verdict cannot follow a
// node to different bytes).
type ScanTx interface {
	// BlobScan returns the verdict for a content address, or ErrNotFound when it has none.
	BlobScan(ctx context.Context, hash [32]byte) (ScanRecord, error)
	// SetBlobScan records a verdict. The update is monotonic unless rec.Override is set:
	//   - infected is never replaced by a non-infected state;
	//   - clean is never replaced by pending/error/skipped.
	// A late retry or a duplicate job therefore cannot erase a detection or turn a completed scan
	// back into "unknown".
	SetBlobScan(ctx context.Context, rec ScanRecord) error
	// ResetBlobScan returns a verdict to pending so an administrator can re-scan content the
	// engine already judged — the reason is a signature-database update, which only takes effect
	// on a fresh scan. It refuses infected with ErrScanInfected: a rescan must not be a way to
	// launder a detection, so leaving that state stays the explicit release operation.
	// The bool reports whether a row changed; a hash with no row is false with a nil error.
	ResetBlobScan(ctx context.Context, hash [32]byte) (bool, error)
	// ScanCounts reports how many content addresses are in each state, for the admin screen and
	// the "unscanned backlog" metric.
	ScanCounts(ctx context.Context) (map[ScanState]int64, error)
}

// ErrScanInfected refuses a reset of a detection. It is a state conflict, not a missing row.
var ErrScanInfected = errors.New("store: an infected verdict cannot be reset; release it instead")

// ErrMountHostKeyConflict reports that a first-use capture lost the compare-and-set: another
// connection pinned a different key first. It is an authentication failure, not a retry.
var ErrMountHostKeyConflict = errors.New("store: the mount already has a different pinned host key")
