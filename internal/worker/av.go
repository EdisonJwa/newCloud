package worker

// The antivirus scan job (M5, rebuilt for the Phase 0 content-security audit).
//
// Design in one paragraph: uploads enqueue an av.scan job in the SAME transaction as the publish,
// and the worker scans asynchronously — a request must not wait on a malware daemon. The cost is a
// window in which a verdict does not exist yet; the payment is the read gate (internal/av/gate.go),
// which refuses content without a clean verdict under the default policy. The verdict is keyed by
// SHA-256, not by node id, so an overwrite cannot make an old scan judge new bytes, deduplicated
// copies share one verdict, and a version keeps the verdict of the revision it actually is.
//
// Three defects this replaces, each of which reported a pass for bytes nobody scanned:
//
//  1. io.LimitReader(rc, max) sent a PREFIX to clamd and treated "stream: OK" as a full scan.
//  2. The tree layout had no hash-addressed reader, so its jobs logged a warning and completed.
//  3. The job named only a node, so a concurrent overwrite could be quarantined for the old
//     revision's signature — and a clean verdict was never persisted at all.
//
// The rule now is narrow and checkable: a `clean` row is written only after the scanner consumed
// every byte AND those bytes hashed to the address the row names. Everything else is pending,
// skipped, or error.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/EdisonJwa/newCloud/internal/audit"
	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/store"
	"github.com/google/uuid"
)

// NodeContent opens a node's bytes through the active layout. It is what makes the tree layout
// scannable: a content-addressed reader can only find bytes the blob layout wrote by hash, while
// the tree layout addresses them by path. Optional: a deployment can wire only the blob reader.
type NodeContent interface {
	OpenNode(ctx context.Context, node store.Node) (io.ReadSeekCloser, error)
}

// WithNodeContent wires the layout-generic reader used by the scanner.
func (w *Worker) WithNodeContent(r NodeContent) *Worker {
	w.nodeContent = r
	return w
}

// scan reasons persisted on a skipped record. They are values, not prose, so the admin screen and
// the metrics can group them.
const (
	scanReasonTooLarge     = av.ReasonTooLarge
	scanReasonNoScanner    = "no_scanner"
	scanReasonUnreadable   = "unreadable"
	scanReasonHashMismatch = "hash_mismatch"
	scanReasonIncomplete   = "incomplete"
	scanReasonSuperseded   = "superseded"
)

const scanEngineClamd = "clamd"

// WithAntivirus wires the scanner. Nil means the deployment runs without one: av.scan jobs
// complete with a warning rather than dead-letter, because a message nobody can act on does
// not become actionable by retrying.
func (w *Worker) WithAntivirus(s av.Scanner, maxScanBytes int64) *Worker {
	w.scanner = s
	w.avMaxBytes = maxScanBytes
	return w
}

// scanNode runs one av.scan payload.
//
// Payload: {"node_id": uuid, "sha256": hex, "size": int}. The hash and size are what the verdict
// belongs to. Older jobs carry only node_id; they still work by reading the node's current
// content address, because refusing them would strand a queue across an upgrade.
func (w *Worker) scanNode(ctx context.Context, payload map[string]any) error {
	nodeID, err := uuid.Parse(stringField(payload, "node_id"))
	if err != nil {
		return Permanent(fmt.Errorf("av.scan: bad node_id %q: %w", stringField(payload, "node_id"), err))
	}

	if w.scanner == nil {
		var rerr error
		if hash, size, ok := scanRecordFromPayload(payload); ok {
			rerr = w.markSkipped(ctx, hash, size, scanReasonNoScanner)
		}
		if rerr != nil {
			return rerr
		}
		w.log.Warn("av.scan completed without a scan: no scanner configured", "node", nodeID)
		return nil
	}

	// Read the node and its current content address. The node may be gone: its bytes can still be
	// referenced by versions or by another owner's deduplicated copy, so the payload's hash is
	// preferred and the node is evidence, not the subject.
	var node store.Node
	var current [32]byte
	hasCurrent := false
	if err := w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		n, gerr := tx.NodeIncludingTrashed(ctx, nodeID)
		if gerr == store.ErrNotFound {
			return nil
		}
		if gerr != nil {
			return gerr
		}
		node = n
		if n.BlobID != nil {
			raw, herr := tx.BlobHash(ctx, *n.BlobID)
			if herr != nil {
				return herr
			}
			if len(raw) == len(current) {
				copy(current[:], raw)
				hasCurrent = true
			}
		}
		return nil
	}); err != nil {
		return err
	}

	target, targetSize, hasTarget := scanRecordFromPayload(payload)
	if !hasTarget {
		if !hasCurrent {
			w.log.Warn("av.scan completed without a scan: the node has no content address",
				"node", nodeID)
			return nil
		}
		target, targetSize = current, node.Size
	}

	// A verdict already exists for these bytes: the queue is idempotent, and a clean record is
	// only reusable when it covered this exact size.
	if done, derr := w.scanSettled(ctx, target, targetSize); derr != nil {
		return derr
	} else if done {
		return nil
	}

	if w.avMaxBytes > 0 && targetSize > w.avMaxBytes {
		// Above the ceiling, the file is NOT scanned. It used to be scanned partially and
		// reported clean; now the record says skipped and the gate decides whether that
		// verdict is acceptable to the deployment.
		if err := w.markSkipped(ctx, target, targetSize, scanReasonTooLarge); err != nil {
			return err
		}
		w.log.Warn("av.scan skipped content above the scan ceiling",
			"node", nodeID, "size", targetSize, "max_scan_bytes", w.avMaxBytes)
		return nil
	}

	// Prefer the node reader when the node still points at the bytes being judged: it is the only
	// reader that works on the tree layout. The blob reader is the fallback for content whose node
	// is gone or was overwritten (versions, deduplicated copies).
	var rc io.ReadSeekCloser
	switch {
	case w.nodeContent != nil && node.ID != uuid.Nil && hasCurrent && current == target:
		rc, err = w.nodeContent.OpenNode(ctx, node)
	case w.blobs != nil:
		rc, err = w.blobs.Open(ctx, target)
	default:
		if err := w.markSkipped(ctx, target, targetSize, scanReasonUnreadable); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		// A storage read failure is retryable: the next attempt may see a published object that
		// the writer had not finished when this job started.
		if merr := w.markError(ctx, target, targetSize, err); merr != nil {
			return merr
		}
		return fmt.Errorf("av.scan: open content: %w", err)
	}
	defer rc.Close()

	// Hash what the scanner actually sees. If the bytes do not match the address the verdict
	// belongs to, the scan is useless: recording it would attach a verdict to content nobody
	// examined. This also closes the tree-layout race where a path is overwritten between the
	// lookup and the read.
	hasher := sha256.New()
	counted := &countingReader{r: io.TeeReader(rc, hasher)}
	verdict, sig, serr := w.scanner.Scan(ctx, counted)
	sum := hasher.Sum(nil)

	complete := counted.n == targetSize
	matches := len(sum) == len(target) && hex.EncodeToString(sum) == hex.EncodeToString(target[:])

	switch {
	case errors.Is(serr, av.ErrStreamTooLarge):
		if err := w.markSkipped(ctx, target, targetSize, scanReasonTooLarge); err != nil {
			return err
		}
		return nil
	case errors.Is(serr, av.ErrScannerUnavailable):
		// Retryable: the daemon being restarted is the common failure, and the queue's backoff is
		// the correct response. The record says error, so a fail-closed gate keeps refusing.
		if err := w.markError(ctx, target, targetSize, serr); err != nil {
			return err
		}
		return fmt.Errorf("av.scan: %w", serr)
	case serr != nil:
		if err := w.markError(ctx, target, targetSize, serr); err != nil {
			return err
		}
		return Permanent(fmt.Errorf("av.scan: %w", serr))
	}

	// A DETECTION from a short read is still a detection about these bytes. The reader is bound to
	// the content address, so a short count means the source ended early: the signature was found in
	// a genuine prefix of `target`. Dropping it would leave the only evidence that these bytes carry
	// malware in a `skipped` row that `unscanned_access: allow` serves — the exact false pass this
	// lifecycle exists to prevent.
	//
	// A hash MISMATCH is different: the bytes read were not the content at `target` at all, so a
	// signature found in them says nothing about `target` and recording it would quarantine innocent
	// content. That stays a skip.
	partialDetection := verdict == av.Infected && !complete
	if !complete || !matches {
		if !partialDetection {
			reason := scanReasonHashMismatch
			if !complete {
				// The count is the primary evidence: a short read cannot be a verdict about the
				// whole file even if its prefix also hashes to something unexpected.
				reason = scanReasonIncomplete
			}
			if err := w.markSkipped(ctx, target, targetSize, reason); err != nil {
				return err
			}
			w.log.Warn("av.scan discarded a verdict that did not cover the content",
				"node", nodeID, "scanned", counted.n, "size", targetSize,
				"hash_match", matches, "reason", reason)
			return nil
		}
		w.log.Warn("av.scan recording a detection from a partial read",
			"node", nodeID, "scanned", counted.n, "size", targetSize, "signature", sig)
	}

	if verdict == av.Clean {
		return w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
			return tx.SetBlobScan(ctx, store.ScanRecord{
				Hash: target, Size: targetSize, State: store.ScanClean,
				ScannedBytes: counted.n, Complete: true, Engine: scanEngineClamd,
			})
		})
	}

	// Quarantine: the verdict is recorded for the CONTENT (which blocks every node, version and
	// deduplicated copy that references it), and the node that triggered the scan is trashed,
	// notified, and audited in one transaction. The trash is presentation; the hash verdict is
	// the isolation, so restoring from the trash does not make the bytes readable again.
	return w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		if err := tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: target, Size: targetSize, State: store.ScanInfected, Signature: sig,
			// Complete stays false for a detection found in a prefix: the verdict is about the
			// content at this address, but the record must not claim the scanner saw all of it.
			ScannedBytes: counted.n, Complete: complete && matches, Engine: scanEngineClamd,
		}); err != nil {
			return fmt.Errorf("av.scan: record verdict: %w", err)
		}

		// Re-read under the transaction: the node may have been overwritten while the scan ran,
		// and trashing it would destroy a revision the scanner never judged.
		live, lerr := tx.Node(ctx, node.ID)
		if lerr != nil && lerr != store.ErrNotFound {
			return lerr
		}
		stillSame := lerr == nil && live.BlobID != nil
		if stillSame {
			raw, herr := tx.BlobHash(ctx, *live.BlobID)
			stillSame = herr == nil && len(raw) == len(target) &&
				hex.EncodeToString(raw) == hex.EncodeToString(target[:])
		}
		if stillSame {
			if terr := tx.Trash(ctx, live.ID); terr != nil && terr != store.ErrNotFound {
				return fmt.Errorf("av.scan: quarantine trash: %w", terr)
			}
			if nerr := tx.Notify(ctx, store.NewNotification{
				UserID: live.OwnerID, Kind: store.NotifyAVQuarantined,
				DedupeKey: "av:" + hex.EncodeToString(target[:]),
				// NO signature here. The uploader reads this inbox, and a signature name is a
				// recipe for the next sample: it says which engine version missed what. The audit
				// row below carries it for the operator, who is the person entitled to it.
				Meta: map[string]any{"name": live.Name},
			}); nerr != nil {
				return nerr
			}
		}
		return tx.Audit(ctx, store.AuditEntry{
			ActorKind: "system", Action: string(audit.ActionAVQuarantine),
			TargetKind: "node", TargetID: node.ID.String(), Result: "ok",
			Metadata: map[string]any{
				"node": node.Name, "owner": node.OwnerID.String(), "signature": sig,
				"sha256": hex.EncodeToString(target[:]), "trashed": stillSame,
			},
		})
	})
}

// scanSettled reports whether a job can complete without scanning: a complete clean verdict for
// this exact content, or an infected verdict that already produced its consequences.
func (w *Worker) scanSettled(ctx context.Context, hash [32]byte, size int64) (bool, error) {
	var settled bool
	err := w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		rec, gerr := tx.BlobScan(ctx, hash)
		if gerr == store.ErrNotFound {
			return nil
		}
		if gerr != nil {
			return gerr
		}
		settled = (rec.State == store.ScanClean && rec.Complete && rec.Size == size) ||
			rec.State == store.ScanInfected
		return nil
	})
	return settled, err
}

// markSkipped records a deliberate non-scan. It returns the store error rather than dropping it:
// a job that "succeeded" while its verdict was never written is invisible work, and the queue's
// retry is the only thing that would have noticed.
func (w *Worker) markSkipped(ctx context.Context, hash [32]byte, size int64, reason string) error {
	return w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: size, State: store.ScanSkipped, Reason: reason,
			Engine: scanEngineClamd,
		})
	})
}

// markError records a retryable failure. Its own error is returned so a store outage is not
// reported as a completed job; the caller decides whether the scan error or the store error is the
// more useful message.
func (w *Worker) markError(ctx context.Context, hash [32]byte, size int64, cause error) error {
	return w.meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: size, State: store.ScanError, Reason: cause.Error(),
			Engine: scanEngineClamd,
		})
	})
}

// scanRecordFromPayload extracts the content identity. Both fields are required together: a hash
// without a size cannot be checked for totality.
func scanRecordFromPayload(payload map[string]any) ([32]byte, int64, bool) {
	var hash [32]byte
	raw := stringField(payload, "sha256")
	if raw == "" {
		return hash, 0, false
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != len(hash) {
		return hash, 0, false
	}
	copy(hash[:], decoded)
	size, ok := intField(payload, "size")
	if !ok || size < 0 {
		return hash, 0, false
	}
	return hash, size, true
}

func stringField(payload map[string]any, key string) string {
	s, _ := payload[key].(string)
	return s
}

// intField reads a JSON number without losing large sizes to float64 rounding for values above
// 2^53. encoding/json decodes into float64 in the generic map the queue uses, so the worker
// accepts both shapes.
func intField(payload map[string]any, key string) (int64, bool) {
	switch v := payload[key].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case jsonNumber:
		n, err := v.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

// jsonNumber is the subset of json.Number the worker needs, without importing encoding/json in
// this file for one type assertion.
type jsonNumber interface{ Int64() (int64, error) }

// countingReader counts the bytes the scanner actually consumed, which is the evidence for
// `complete`.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
