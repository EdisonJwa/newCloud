package av

// EnqueueScan puts the verdict for one content address into the lifecycle and queues the job that
// will produce it. Called INSIDE the write's transaction, so a publish cannot commit without its
// scan job (the same rule the search index enqueue follows).
//
// The pending row is written before the job on purpose: the read gate treats a missing row and a
// pending row the same way, but the admin screen and the backlog metric can only distinguish work
// that was queued from work nobody ever created.

import (
	"context"
	"encoding/hex"

	"github.com/EdisonJwa/newCloud/internal/store"
	"github.com/google/uuid"
)

// EnqueueScan records a pending verdict and queues one av.scan job for these bytes.
func EnqueueScan(ctx context.Context, tx store.Tx, nodeID uuid.UUID, hash [32]byte, size int64) error {
	if err := tx.SetBlobScan(ctx, store.ScanRecord{
		Hash: hash, Size: size, State: store.ScanPending,
	}); err != nil {
		return err
	}
	sum := hex.EncodeToString(hash[:])
	return tx.Enqueue(ctx, store.Job{
		Kind: "av.scan", DedupeKey: "av:" + sum,
		Payload: map[string]any{
			"node_id": nodeID.String(),
			"sha256":  sum,
			"size":    size,
		},
	})
}
