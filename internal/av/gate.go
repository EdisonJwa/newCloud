package av

// Read gating for the content-security lifecycle.
//
// The scan is asynchronous, so a file exists before a verdict does. What makes that safe is not
// the queue; it is this gate. Every path that turns a node into bytes asks it first, and the
// answer is derived from the CONTENT ADDRESS, so rename, copy, deduplication, version restore and
// a concurrent overwrite all resolve to the same verdict.
//
// The posture is configuration, not a constant. `deny` is the default when scanning is enabled:
// an unscanned file is not known to be safe, and a product that says "audit-first" cannot call
// unknown "allow". Operators who need availability over that guarantee can choose `allow`, and
// the choice is explicit, logged, and visible in the admin status endpoint.

import (
	"context"
	"errors"
	"fmt"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// Access is the configured answer for content without a clean verdict.
type Access string

const (
	// AccessDeny refuses reads until the content is clean. The default.
	AccessDeny Access = "deny"
	// AccessAllow serves content whose verdict is pending, errored, or skipped.
	AccessAllow Access = "allow"
)

// Valid reports whether a is a supported access policy.
func (a Access) Valid() bool { return a == AccessDeny || a == AccessAllow }

// Policy is the read-side posture.
type Policy struct {
	// Enabled is false when no scanner is configured. The gate then allows everything, because
	// there is no verdict to wait for and pretending otherwise would deny every read.
	Enabled bool
	// OnUnscanned covers pending, error, and unknown (no row).
	OnUnscanned Access
	// OnOversize covers skipped content whose reason is the size cap. It is separate because a
	// deployment may accept the risk of a large unscanned file while still refusing a file whose
	// scan simply has not run yet.
	OnOversize Access
}

// BlockReason classifies a refusal so the HTTP layer can choose a status and a message.
type BlockReason string

const (
	// BlockPending means the content has no verdict yet, or the scan failed.
	BlockPending BlockReason = "pending"
	// BlockInfected means the scanner named a signature.
	BlockInfected BlockReason = "infected"
	// BlockSkipped means the content was deliberately not scanned (oversize or unreadable).
	BlockSkipped BlockReason = "skipped"
)

// BlockedError is returned when content may not be read.
type BlockedError struct {
	Reason    BlockReason
	State     store.ScanState
	Signature string
	Detail    string
}

func (e *BlockedError) Error() string {
	switch e.Reason {
	case BlockInfected:
		return fmt.Sprintf("av: content is quarantined (%s)", e.Signature)
	case BlockSkipped:
		return "av: content was not scanned: " + e.Detail
	default:
		return fmt.Sprintf("av: content is awaiting a scan (state %s)", e.State)
	}
}

// Blocked reports whether err is a gate refusal.
func Blocked(err error) (*BlockedError, bool) {
	var b *BlockedError
	if errors.As(err, &b) {
		return b, true
	}
	return nil, false
}

// Gate answers whether a content address may be read.
type Gate struct {
	meta store.Store
	pol  Policy
}

// NewGate builds a gate. A nil store or a disabled policy makes Allow a no-op.
func NewGate(meta store.Store, pol Policy) *Gate {
	return &Gate{meta: meta, pol: pol}
}

// Policy returns the posture in force, for the admin status response.
func (g *Gate) Policy() Policy { return g.pol }

// AllowHash checks one content address. A missing verdict is treated as pending: "nobody has
// looked" and "a look is queued" are the same answer to a reader.
//
// A recorded INFECTION is checked even when scanning is disabled. Turning the scanner off stops
// new verdicts; it does not make a detection untrue, and a configuration change must not become a
// way to serve known-malware bytes. Everything else about unscanned content follows the policy.
func (g *Gate) AllowHash(ctx context.Context, hash [32]byte) error {
	if g == nil || g.meta == nil {
		return nil
	}
	rec := store.ScanRecord{Hash: hash, State: store.ScanPending}
	err := g.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		got, gerr := tx.BlobScan(ctx, hash)
		if gerr == store.ErrNotFound {
			// No row: "nobody has looked" is answered exactly like "a look is queued".
			return nil
		}
		rec = got
		return gerr
	})
	if err != nil {
		// A failure to read the verdict is not permission to serve. This is the same
		// fail-closed direction as the audit recorder: unknown is not clean.
		return &BlockedError{Reason: BlockPending, State: store.ScanError,
			Detail: "the scan verdict could not be read: " + err.Error()}
	}
	// The detection outranks the posture. This line is why disabling the scanner cannot
	// un-quarantine content: the verdict is a fact about the bytes.
	if rec.State == store.ScanInfected {
		return &BlockedError{Reason: BlockInfected, State: rec.State, Signature: rec.Signature}
	}
	if !g.pol.Enabled {
		return nil
	}
	switch rec.State {
	case store.ScanClean:
		if rec.Complete {
			return nil
		}
		return &BlockedError{Reason: BlockPending, State: rec.State,
			Detail: "the scan did not cover the whole file"}
	case store.ScanSkipped:
		if rec.Reason == ReasonTooLarge && g.pol.OnOversize == AccessAllow {
			return nil
		}
		if g.pol.OnUnscanned == AccessAllow && rec.Reason != ReasonTooLarge {
			return nil
		}
		return &BlockedError{Reason: BlockSkipped, State: rec.State, Detail: rec.Reason}
	default: // pending, error, or no row
		if g.pol.OnUnscanned == AccessAllow {
			return nil
		}
		return &BlockedError{Reason: BlockPending, State: rec.State, Detail: rec.Reason}
	}
}

// AllowNode checks the content a node currently points at. A directory has no content and is
// always allowed; the caller's own checks decide whether it may be listed.
func (g *Gate) AllowNode(ctx context.Context, node store.Node) error {
	if g == nil || node.BlobID == nil {
		return nil
	}
	var hash [32]byte
	err := g.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		raw, herr := tx.BlobHash(ctx, *node.BlobID)
		if herr != nil {
			return herr
		}
		if len(raw) != len(hash) {
			return fmt.Errorf("av: content address has %d bytes, want 32", len(raw))
		}
		copy(hash[:], raw)
		return nil
	})
	if err != nil {
		return &BlockedError{Reason: BlockPending, State: store.ScanError,
			Detail: "the content address could not be read: " + err.Error()}
	}
	return g.AllowHash(ctx, hash)
}

// ReasonTooLarge is the persisted reason for content above the configured scan ceiling.
const ReasonTooLarge = "too_large"
