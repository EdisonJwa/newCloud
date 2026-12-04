package av

// Read-gate tests. The gate is the half of the lifecycle that makes an asynchronous scanner safe:
// a verdict that is not persisted or not consulted is indistinguishable from no scanning at all.

import (
	"context"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/store"
)

func testGate(t *testing.T, pol Policy) (*Gate, *store.Memory, [32]byte) {
	t.Helper()
	m := store.NewMemory()
	var hash [32]byte
	for i := range hash {
		hash[i] = byte(0xa0 + i)
	}
	return NewGate(m, pol), m, hash
}

func TestGateDisabledAllowsEverything(t *testing.T) {
	g, _, hash := testGate(t, Policy{Enabled: false, OnUnscanned: AccessDeny})
	if err := g.AllowHash(context.Background(), hash); err != nil {
		t.Fatalf("a gate with no scanner refused content: %v", err)
	}
}

func TestGateDefaultDeniesMissingAndPending(t *testing.T) {
	g, m, hash := testGate(t, Policy{Enabled: true, OnUnscanned: AccessDeny})

	if err := g.AllowHash(context.Background(), hash); err == nil {
		t.Fatal("content with no verdict was allowed; unknown is what deny means")
	} else if blocked, ok := Blocked(err); !ok || blocked.Reason != BlockPending {
		t.Fatalf("missing verdict answered %v, want pending", err)
	}

	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{Hash: hash, Size: 4, State: store.ScanPending})
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.AllowHash(context.Background(), hash); err == nil {
		t.Fatal("pending content was allowed under a deny posture")
	}
}

func TestGateAllowsCleanAndRefusesInfected(t *testing.T) {
	g, m, hash := testGate(t, Policy{Enabled: true, OnUnscanned: AccessAllow})
	ctx := context.Background()

	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 4, State: store.ScanClean, Complete: true, ScannedBytes: 4,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.AllowHash(ctx, hash); err != nil {
		t.Fatalf("clean, complete content was refused: %v", err)
	}

	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 4, State: store.ScanInfected, Signature: "Test.EICAR",
			Complete: true, ScannedBytes: 4,
		})
	}); err != nil {
		t.Fatal(err)
	}
	// Infected is refused even under the most permissive posture: there is no "allow malware"
	// setting, and adding one would make the rest of the lifecycle theatre.
	err := g.AllowHash(ctx, hash)
	blocked, ok := Blocked(err)
	if !ok || blocked.Reason != BlockInfected {
		t.Fatalf("infected content answered %v, want a BlockInfected refusal", err)
	}
}

func TestGateSeparatesOversizeFromUnscanned(t *testing.T) {
	ctx := context.Background()

	// Skipped for size: the oversize policy decides, not the unscanned policy.
	g, m, hash := testGate(t, Policy{
		Enabled: true, OnUnscanned: AccessDeny, OnOversize: AccessAllow,
	})
	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 1 << 30, State: store.ScanSkipped, Reason: ReasonTooLarge,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.AllowHash(ctx, hash); err != nil {
		t.Fatalf("oversize content was refused although the oversize policy allows it: %v", err)
	}

	// And the converse: a deployment that denies oversize refuses it while allowing ordinary
	// content whose scan has not finished.
	g, m, hash = testGate(t, Policy{
		Enabled: true, OnUnscanned: AccessAllow, OnOversize: AccessDeny,
	})
	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 1 << 30, State: store.ScanSkipped, Reason: ReasonTooLarge,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.AllowHash(ctx, hash); err == nil {
		t.Fatal("oversize content was allowed although the oversize policy denies it")
	}
}

// TestGateFollowsTheContentNotTheNode is the reason the verdict is keyed by SHA-256: two nodes
// with the same bytes share one answer, and a node that starts pointing at new bytes gets the
// new content's answer.
func TestGateFollowsTheContentNotTheNode(t *testing.T) {
	m := store.NewMemory()
	ctx := context.Background()
	u := m.AddUser(store.User{Username: "gate-owner", Email: "gate@example.test", Role: "user"})
	var node store.Node
	hash := [32]byte{7}
	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		root, rerr := tx.EnsureRoot(ctx, u.ID)
		if rerr != nil {
			return rerr
		}
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{NewFile: store.NewFile{
			OwnerID: u.ID, ParentID: root.ID, Name: "f.txt", Size: 2,
			Mime: "text/plain", ETag: "e",
			BlobID: m.BlobIDFor(ctx, hash, 2), BlobHash: hash,
		}})
		node = n
		return werr
	}); err != nil {
		t.Fatal(err)
	}

	g := NewGate(m, Policy{Enabled: true, OnUnscanned: AccessDeny})
	if err := g.AllowNode(ctx, node); err == nil {
		t.Fatal("an unscanned node was allowed")
	}
	if err := m.WithTx(ctx, func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 2, State: store.ScanClean, Complete: true, ScannedBytes: 2,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := g.AllowNode(ctx, node); err != nil {
		t.Fatalf("a clean node was refused: %v", err)
	}

	// A directory carries no content and is always allowed; its listing rights are a separate
	// authorization question.
	dir := store.Node{Kind: store.KindDir, ID: node.ID}
	if err := g.AllowNode(ctx, dir); err != nil {
		t.Fatalf("a directory was refused by the content gate: %v", err)
	}

	// A read failure is not permission: the gate must fail closed when the verdict cannot be
	// looked up, even under an allow-unscanned posture. A store that reports itself unavailable
	// forces that branch deterministically.
	broken := store.NewMemory()
	broken.BreakForTest()
	g2 := NewGate(broken, Policy{Enabled: true, OnUnscanned: AccessAllow})
	if err := g2.AllowHash(ctx, hash); err == nil {
		t.Fatal("a verdict lookup failure was treated as permission")
	}
}

// TestGateStillBlocksAKnownInfectionWhenScanningIsDisabled is the P0 4.2 invariant: disabling the
// scanner stops new verdicts; it does not make an old detection untrue. A configuration change
// must not be a way to serve bytes a scanner already identified as malware.
func TestGateStillBlocksAKnownInfectionWhenScanningIsDisabled(t *testing.T) {
	g, m, hash := testGate(t, Policy{Enabled: false, OnUnscanned: AccessAllow, OnOversize: AccessAllow})
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 4, State: store.ScanInfected, Signature: "Old.Detection",
			Complete: true, ScannedBytes: 4, Engine: "test",
		})
	}); err != nil {
		t.Fatal(err)
	}
	err := g.AllowHash(context.Background(), hash)
	blocked, ok := Blocked(err)
	if !ok || blocked.Reason != BlockInfected {
		t.Fatalf("an infected verdict with scanning disabled answered %v, want BlockInfected: "+
			"turning the scanner off would otherwise un-quarantine known malware", err)
	}
}
