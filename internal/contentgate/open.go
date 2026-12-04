// Package contentgate opens a node's bytes for reading in a way that is bound to the
// content-security verdict that was checked.
//
// It exists because two surfaces (the JSON/content-origin server and the WebDAV handler) must
// behave identically here, and the check and the open are one decision, not two. A gate that
// approves address A and an open that resolves a path can disagree when a writer lands in the
// window between them; that window is how a clean verdict becomes cover for unscanned bytes.
package contentgate

import (
	"context"
	"errors"
	"io"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/storage/layout"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// ErrChangedDuringOpen is returned when the tree layout's path no longer names the content whose
// verdict was checked. It is a retryable condition, not damage.
var ErrChangedDuringOpen = errors.New("contentgate: the file changed while it was being opened")

// Open resolves the node's content address, gates it, and opens THAT address.
//
// addressable says whether the layout honours layout.Node.Hash. The blob layout does; the tree
// layout cannot, because it has no addressable version (ADR-0003). For the tree layout the node is
// re-read after the open: if the address changed, the handle is closed and
// ErrChangedDuringOpen is returned, which the caller answers as "pending" (423) rather than
// streaming a revision nobody judged.
//
// A nil gate means no content-security policy is wired; the open then follows the path as before.
func Open(
	ctx context.Context,
	meta store.Store,
	content layout.ContentStore,
	gate *av.Gate,
	addressable bool,
	ownerID uuid.UUID,
	node store.Node,
	rel string,
) (io.ReadSeekCloser, error) {
	var gated [32]byte
	haveGated := false
	if node.BlobID != nil && gate != nil {
		if err := meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
			raw, err := tx.BlobHash(ctx, *node.BlobID)
			if err != nil {
				return err
			}
			if len(raw) == len(gated) {
				copy(gated[:], raw)
				haveGated = true
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if gate != nil {
		if haveGated {
			if err := gate.AllowHash(ctx, gated); err != nil {
				return nil, err
			}
		} else if err := gate.AllowNode(ctx, node); err != nil {
			return nil, err
		}
	}

	ln := layout.Node{Owner: ownerID.String(), Path: rel}
	if haveGated {
		ln.Hash = gated
	}
	rc, err := content.Open(ctx, ln)
	if err != nil {
		return nil, err
	}
	if haveGated && gate != nil && !addressable {
		// Tree layout: the path is the identity, so confirm it still names the address that was
		// judged. Closing here refuses this request; it does not roll back anyone's write.
		var now [32]byte
		changed := false
		if err := meta.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
			live, lerr := tx.Node(ctx, node.ID)
			if lerr != nil || live.BlobID == nil {
				changed = true
				return nil
			}
			raw, herr := tx.BlobHash(ctx, *live.BlobID)
			if herr != nil || len(raw) != len(now) {
				changed = true
				return nil
			}
			copy(now[:], raw)
			changed = now != gated
			return nil
		}); err != nil {
			rc.Close()
			return nil, err
		}
		if changed {
			rc.Close()
			return nil, ErrChangedDuringOpen
		}
	}
	return rc, nil
}
