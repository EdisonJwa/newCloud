package server

// Administrator surface for the content-security lifecycle.
//
// Two operations cannot be left to direct database access: re-running a scan whose first attempt
// was skipped or failed, and releasing a false positive. Without them an operator's only remedies
// are "wait" and "delete the file", and deleting evidence to clear a false positive is the habit
// the verdict table exists to prevent.

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// errScanNotInfected marks a release request for content whose verdict is not infected. It is a
// conflict with the record's state, not a missing record: answering 404 would tell the operator the
// hash is unknown when the hash is known and clean, skipped, or pending.
var errScanNotInfected = errors.New("scan verdict is not infected")

// handleAdminAVStatus reports the posture and the backlog.
func (s *Server) handleAdminAVStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	cfg := s.deps.Config.AV
	out := map[string]any{
		"enabled": cfg.Enabled,
		"policy": map[string]any{
			"unscanned_access": cfg.UnscannedAccess,
			"oversize_access":  cfg.OversizeAccess,
			"max_scan_bytes":   cfg.MaxScanBytes,
		},
	}
	if cfg.Enabled {
		var counts map[store.ScanState]int64
		if err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
			got, cerr := tx.ScanCounts(ctx)
			counts = got
			return cerr
		}); err != nil {
			s.writeStoreError(w, err)
			return
		}
		out["counts"] = counts
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAdminAVRescan queues scans for one node or for a page of live files.
//
// Paging is explicit (`after` + `limit`) because "rescan everything" on a large deployment is not
// one transaction. A caller that omits both gets the first page and the cursor to continue.
func (s *Server) handleAdminAVRescan(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if !s.deps.Config.AV.Enabled {
		writeError(w, http.StatusServiceUnavailable, "av_disabled",
			"antivirus scanning is not enabled on this deployment")
		return
	}

	var body struct {
		NodeID string `json:"node_id"`
		After  string `json:"after"`
		Limit  int    `json:"limit"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Limit <= 0 || body.Limit > 1000 {
		body.Limit = 200
	}

	queued := 0
	var next uuid.UUID
	target := "av"
	if body.NodeID != "" {
		nodeID, perr := uuid.Parse(body.NodeID)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid_node", "node_id must be a uuid")
			return
		}
		target = "node:" + nodeID.String()
		var scanned bool
		err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
			node, nerr := tx.NodeIncludingTrashed(ctx, nodeID)
			if nerr != nil {
				return nerr
			}
			if node.BlobID == nil {
				return nil // a directory has no content to scan
			}
			var qerr error
			scanned, qerr = s.enqueueForNode(ctx, tx, node)
			return qerr
		})
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if scanned {
			queued = 1
		}
	} else {
		after := uuid.Nil
		if body.After != "" {
			parsed, perr := uuid.Parse(body.After)
			if perr != nil {
				writeError(w, http.StatusBadRequest, "invalid_cursor", "after must be a uuid")
				return
			}
			after = parsed
		}
		err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
			nodes, nerr := tx.NodesAfter(ctx, after, body.Limit)
			if nerr != nil {
				return nerr
			}
			for _, node := range nodes {
				next = node.ID
				if node.IsDir() || node.TrashedAt != nil || node.BlobID == nil {
					continue
				}
				didQueue, qerr := s.enqueueForNode(ctx, tx, node)
				if qerr != nil {
					return qerr
				}
				if didQueue {
					queued++
				}
			}
			return nil
		})
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
	}

	// One audit row for the request, not one per file: the operator action is "rescan this
	// page", and a page of 200 files is still one decision.
	_ = s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
		return tx.Audit(ctx, store.AuditEntry{
			ActorKind: "user", ActorUserID: actor.Ptr(), ActorEmail: actor.Email(),
			ActorIP: clientIP(r), UserAgent: r.UserAgent(),
			Action: "av.rescan", TargetKind: "scan", TargetID: target, Result: "ok",
			Metadata: map[string]any{"queued": queued},
		})
	})

	out := map[string]any{"queued": queued}
	if next != uuid.Nil {
		out["next"] = next.String()
	}
	writeJSON(w, http.StatusOK, out)
}

// enqueueForNode resolves a node's content address, resets its verdict and queues its scan. The
// bool reports whether a job was actually queued, so the response cannot claim work that will not
// happen.
//
// A re-scan must actually re-run the scanner: a clean verdict is monotonic, so writing `pending`
// over it would be refused and the job would settle immediately on the old verdict. The row is
// reset first, which is the administrative decision this endpoint exists to express. Infected is
// not resettable — that is the release endpoint's job, with its reason and audit row — so such a
// node reports false rather than inflating the count.
func (s *Server) enqueueForNode(ctx context.Context, tx store.Tx, node store.Node) (bool, error) {
	if node.BlobID == nil {
		return false, nil
	}
	raw, err := tx.BlobHash(ctx, *node.BlobID)
	if err != nil {
		return false, err
	}
	if len(raw) != 32 {
		return false, nil
	}
	var hash [32]byte
	copy(hash[:], raw)
	// A missing row is the normal state for content that never reached the worker; EnqueueScan
	// writes the pending row itself. A reset row is pending already, so both cases converge here.
	//
	// ErrNotFound is treated as "nothing to reset" rather than an error even though the store
	// contract says a missing row is (false, nil): a backend that answered differently would
	// otherwise abort the whole page for the one kind of content a rescan exists to adopt. The
	// contract is still the contract — the conformance suite pins it — this is the caller refusing
	// to turn a divergence into a failed operation.
	if _, err := tx.ResetBlobScan(ctx, hash); err != nil {
		if errors.Is(err, store.ErrScanInfected) {
			// Leave it: the release endpoint is the way through, and counting an infected file as
			// "queued for rescan" would report work that cannot start.
			return false, nil
		}
		if errors.Is(err, store.ErrNotFound) {
			return true, av.EnqueueScan(ctx, tx, node.ID, hash, node.Size)
		}
		return false, err
	}
	return true, av.EnqueueScan(ctx, tx, node.ID, hash, node.Size)
}

// handleAdminAVRelease clears an infected verdict after a false-positive review.
//
// It is the ONLY write that can replace infected, it requires an administrator, and it names
// itself in the record. The audit row carries the reason, because "who released this and why" is
// the question an incident review asks.
func (s *Server) handleAdminAVRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body struct {
		SHA256 string `json:"sha256"`
		Reason string `json:"reason"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	raw, derr := hex.DecodeString(body.SHA256)
	if derr != nil || len(raw) != 32 {
		writeError(w, http.StatusBadRequest, "invalid_hash", "sha256 must be 64 hex characters")
		return
	}
	var hash [32]byte
	copy(hash[:], raw)

	err := s.deps.Meta.WithTx(r.Context(), func(ctx context.Context, tx store.Tx) error {
		rec, gerr := tx.BlobScan(ctx, hash)
		if gerr != nil {
			return gerr
		}
		if rec.State != store.ScanInfected {
			return errScanNotInfected
		}
		if serr := tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: rec.Size, State: store.ScanClean, Complete: true,
			ScannedBytes: rec.Size, Engine: "admin-release", Override: true,
		}); serr != nil {
			return serr
		}
		return tx.Audit(ctx, store.AuditEntry{
			ActorKind: "user", ActorUserID: actor.Ptr(), ActorEmail: actor.Email(),
			ActorIP: clientIP(r), UserAgent: r.UserAgent(),
			Action: "av.release", TargetKind: "scan", TargetID: body.SHA256, Result: "ok",
			Metadata: map[string]any{
				"signature": rec.Signature, "reason": body.Reason,
			},
		})
	})
	if err != nil {
		if errors.Is(err, errScanNotInfected) {
			writeError(w, http.StatusConflict, "not_infected",
				"only an infected verdict can be released; re-scan the content instead")
			return
		}
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": body.SHA256})
}
