package contentgate_test

// The gated open is the seam where a scan verdict and the bytes it covers must stay attached.
// These tests pin that attachment directly, because the surfaces that call it (API download,
// content origin, shares, thumbnails, ZIP, WebDAV) all inherit whatever it does.

import (
	"context"
	"crypto/sha256"
	"io"
	"strings"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/contentgate"
	"github.com/EdisonJwa/newCloud/internal/storage/layout"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// recordingContent records the layout.Node each Open receives and serves bytes by that node's
// Hash when set, or a "path" body when not — which models the blob layout's two behaviours.
type recordingContent struct {
	byHash   map[[32]byte]string
	pathBody string
	gotHash  [32]byte
	calls    int
}

func (r *recordingContent) Open(_ context.Context, n layout.Node) (io.ReadSeekCloser, error) {
	r.calls++
	r.gotHash = n.Hash
	body := r.pathBody
	if n.Hash != ([32]byte{}) {
		if b, ok := r.byHash[n.Hash]; ok {
			body = b
		}
	}
	return nopCloser{strings.NewReader(body)}, nil
}

func (r *recordingContent) Stat(context.Context, layout.Node) (layout.Node, error) {
	return layout.Node{}, nil
}
func (r *recordingContent) Put(context.Context, layout.Node, io.Reader, int64) (layout.PutResult, error) {
	return layout.PutResult{}, nil
}
func (r *recordingContent) Mkdir(context.Context, layout.Node) error             { return nil }
func (r *recordingContent) Move(context.Context, layout.Node, layout.Node) error { return nil }
func (r *recordingContent) Delete(context.Context, layout.Node) error            { return nil }
func (r *recordingContent) List(context.Context, layout.Node, int) ([]layout.Node, error) {
	return nil, nil
}
func (r *recordingContent) Walk(context.Context, layout.Node, func(layout.Node) error) error {
	return nil
}
func (r *recordingContent) Capabilities() layout.Caps { return layout.CapsFor(layout.ModeBlob) }
func (r *recordingContent) Mode() layout.Mode         { return layout.ModeBlob }

type nopCloser struct{ *strings.Reader }

func (nopCloser) Close() error { return nil }

// fixture builds a user, a blob row, a node and a clean verdict for `content`.
func fixture(t *testing.T, content string) (*store.Memory, store.Node, [32]byte) {
	t.Helper()
	m := store.NewMemory()
	u := m.AddUser(store.User{Username: "alice", Email: "alice@example.test", Role: "user"})
	root, err := m.EnsureRoot(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	blobID := m.BlobIDFor(context.Background(), sum, int64(len(content)))
	var node store.Node
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{NewFile: store.NewFile{
			OwnerID: u.ID, ParentID: root.ID, Name: "f.txt",
			Size: int64(len(content)), Mime: "text/plain", ETag: "e", BlobID: blobID, BlobHash: sum,
		}})
		node = n
		return werr
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: sum, Size: int64(len(content)), State: store.ScanClean,
			Complete: true, ScannedBytes: int64(len(content)), Engine: "test",
		})
	}); err != nil {
		t.Fatal(err)
	}
	return m, node, sum
}

// TestOpenPassesTheGatedAddressToTheLayout is the anti-drift assertion: the address the gate
// approved is the address the content store is asked for. Without this, WebDAV (or any caller)
// can pass only a path and reopen the race the helper exists to close.
func TestOpenPassesTheGatedAddressToTheLayout(t *testing.T) {
	content := "the judged revision"
	m, node, sum := fixture(t, content)
	gate := av.NewGate(m, av.Policy{Enabled: true, OnUnscanned: av.AccessDeny})

	store := &recordingContent{
		byHash:   map[[32]byte]string{sum: content},
		pathBody: "some other revision",
	}
	rc, err := contentgate.Open(context.Background(), m, store, gate, true, node.OwnerID, node, "f.txt")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()

	if store.gotHash != sum {
		t.Fatalf("the layout was asked for %x, not the gated %x: a path open can serve a "+
			"different revision", store.gotHash, sum)
	}
	if string(body) != content {
		t.Fatalf("served %q, want the gated bytes", string(body))
	}
}

// TestOpenRefusesInfectedBeforeOpening: a blocked verdict must not even reach the content store.
func TestOpenRefusesInfectedBeforeOpening(t *testing.T) {
	content := "condemned"
	m, node, sum := fixture(t, content)
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: sum, Size: int64(len(content)), State: store.ScanInfected,
			Complete: true, ScannedBytes: int64(len(content)), Engine: "test",
		})
	}); err != nil {
		t.Fatal(err)
	}
	gate := av.NewGate(m, av.Policy{Enabled: true, OnUnscanned: av.AccessDeny})
	layoutStore := &recordingContent{byHash: map[[32]byte]string{sum: content}}

	_, err := contentgate.Open(context.Background(), m, layoutStore, gate, true, node.OwnerID, node, "f.txt")
	if _, ok := av.Blocked(err); !ok {
		t.Fatalf("open of infected content = %v, want a gate refusal", err)
	}
	if layoutStore.calls != 0 {
		t.Fatalf("the content store was opened %d times for infected bytes", layoutStore.calls)
	}
}

// TestOpenRefusesWhenTheTreePathChanged: the tree layout cannot open by address, so a change
// between the gate and the open must refuse rather than stream a revision nobody judged.
func TestOpenRefusesWhenTheTreePathChanged(t *testing.T) {
	content := "the judged revision"
	m, node, _ := fixture(t, content)
	gate := av.NewGate(m, av.Policy{Enabled: true, OnUnscanned: av.AccessDeny})

	other := sha256.Sum256([]byte("the replacement"))
	layoutStore := &treeChangingContent{onOpen: func() {
		// A concurrent writer replaces the node while the file is being opened.
		if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			_, uerr := tx.UpdateFile(ctx, store.UpdateFile{
				NodeID: node.ID, Size: 13, Mime: "text/plain", ETag: "new",
				BlobID: m.BlobIDFor(ctx, other, 13), BlobHash: other,
			})
			return uerr
		}); err != nil {
			t.Fatal(err)
		}
	}}

	_, err := contentgate.Open(context.Background(), m, layoutStore, gate, false, node.OwnerID, node, "f.txt")
	if err == nil {
		t.Fatal("an open that raced a node replacement was served")
	}
}

// treeChangingContent ignores Hash, like the tree layout does, and fires onOpen before returning.
type treeChangingContent struct {
	recordingContent
	onOpen func()
}

func (c *treeChangingContent) Open(ctx context.Context, n layout.Node) (io.ReadSeekCloser, error) {
	if c.onOpen != nil {
		c.onOpen()
	}
	body := c.pathBody
	if body == "" {
		body = "whatever the path names now"
	}
	return nopCloser{strings.NewReader(body)}, nil
}

var _ layout.ContentStore = (*recordingContent)(nil)

// TestTreeLayoutHasNoHandleIdentityProofYet pins a LIMITATION, not desired behaviour.
//
// The tree layout has no addressable version: Open resolves a path, and the post-open metadata
// recheck can only prove that the NODE's recorded address is unchanged. When a writer has already
// renamed new bytes into the path but has not yet committed the metadata (physical-first publish),
// the recheck sees the old address and passes while the handle serves the new bytes. The same gap
// exists for a same-size out-of-band replacement.
//
// The architectural fix is ADR-0013's publication fence (internal/fence + consistency.OpenLive),
// which is implemented but has NO production call sites — see docs/security/security-findings.md
// SEC-023 and backlog CS-28. This test will fail when that fence is wired, which is the signal to
// change it to assert a refusal.
func TestTreeLayoutHasNoHandleIdentityProofYet(t *testing.T) {
	oldContent := "the bytes whose verdict was checked"
	m, node, _ := fixture(t, oldContent)
	gate := av.NewGate(m, av.Policy{Enabled: true, OnUnscanned: av.AccessDeny})

	// Physical-first publish: the path now returns new bytes, metadata still names the old address.
	layoutStore := &treeChangingContent{}
	layoutStore.pathBody = "new bytes nobody scanned"

	rc, err := contentgate.Open(context.Background(), m, layoutStore, gate, false, node.OwnerID, node, "f.txt")
	if err != nil {
		t.Fatalf("current behaviour refuses this case (%v); if the fence landed, flip this test "+
			"to assert refusal", err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "new bytes nobody scanned" {
		t.Fatalf("handle served %q; the limitation this test pins has changed", string(body))
	}
}

// TestBlobLayoutKeepsTheVerifiedBytes is the contrast: the addressable layout asks for the gated
// hash, so a path change cannot substitute bytes.
func TestBlobLayoutKeepsTheVerifiedBytes(t *testing.T) {
	oldContent := "the bytes whose verdict was checked"
	m, node, sum := fixture(t, oldContent)
	gate := av.NewGate(m, av.Policy{Enabled: true, OnUnscanned: av.AccessDeny})
	layoutStore := &recordingContent{
		byHash:   map[[32]byte]string{sum: oldContent},
		pathBody: "new bytes nobody scanned",
	}
	rc, err := contentgate.Open(context.Background(), m, layoutStore, gate, true, node.OwnerID, node, "f.txt")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != oldContent {
		t.Fatalf("blob layout served %q, want the verified bytes", string(body))
	}
}
