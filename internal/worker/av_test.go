package worker

// Antivirus job tests (M5). The scanner is the package's own interface, so these speak
// verdicts without a daemon; the protocol the daemon speaks is covered by internal/av
// against a real TCP listener. What only this package can prove is the CONSEQUENCE of a
// verdict: quarantine, notify and audit land in one transaction, and the clean path touches
// nothing.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/blob"
	"github.com/EdisonJwa/newCloud/internal/store"
	"github.com/google/uuid"
)

// verdictScanner answers every scan with a fixed verdict.
type verdictScanner struct {
	verdict av.Verdict
	sig     string
	err     error
	scanned int
}

func (s *verdictScanner) Scan(ctx context.Context, r io.Reader) (av.Verdict, string, error) {
	s.scanned++
	_, _ = io.Copy(io.Discard, r)
	return s.verdict, s.sig, s.err
}

// blobReaderFor satisfies the scrub's BlobReader with in-memory bytes.
type blobReaderFor struct{ data string }

func (b blobReaderFor) Open(ctx context.Context, h blob.Hash) (io.ReadSeekCloser, error) {
	return nopCloser{strings.NewReader(b.data)}, nil
}

type nopCloser struct{ *strings.Reader }

func (nopCloser) Close() error { return nil }

// eicarContent is the standard antivirus test string. No live malware is used anywhere.
const eicarContent = "X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"

// infectedFixture creates a user, a root, a file node whose blob is registered, and returns
// the node. The blob id comes from the store's own BlobIDFor, exactly as the publish path
// obtains it.
func infectedFixture(t *testing.T, m *store.Memory) (store.User, store.Node) {
	t.Helper()
	u := m.AddUser(store.User{Username: "av-owner", Email: "av@example.test", Role: "user"})
	content := eicarContent
	sum := sha256.Sum256([]byte(content))
	blobID := m.BlobIDFor(context.Background(), sum, int64(len(content)))

	var node store.Node
	err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		root, rerr := tx.EnsureRoot(ctx, u.ID)
		if rerr != nil {
			return rerr
		}
		n, _, werr := tx.WriteFile(ctx, store.WriteFile{
			NewFile: store.NewFile{
				OwnerID: u.ID, ParentID: root.ID, Name: "eicar.txt",
				Size: int64(len(content)), Mime: "text/plain",
				ETag: "probe", BlobID: blobID, BlobHash: sum,
			},
		})
		node = n
		return werr
	})
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return u, node
}

func TestAVScanQuarantinesNotifiesAndAuditsInOnePass(t *testing.T) {
	w, m := testWorker(t)
	scanner := &verdictScanner{verdict: av.Infected, sig: "Win.Test.EICAR.HSTR-1"}
	w.WithAntivirus(scanner, 1<<20).WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	owner, node := infectedFixture(t, m)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": node.ID.String()}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Quarantined: the node is gone from the live tree (it sits in the owner's trash).
	// Notified: the owner's inbox holds exactly the av.quarantined row.
	var live bool
	var kinds []string
	err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		if _, gerr := tx.Node(ctx, node.ID); gerr == nil {
			live = true
		}
		items, _, _, lerr := tx.Notifications(ctx, owner.ID, "", 10)
		for _, n := range items {
			kinds = append(kinds, n.Kind)
		}
		return lerr
	})
	if err != nil {
		t.Fatal(err)
	}
	if live {
		t.Fatal("an infected file is still live after the scan")
	}
	if len(kinds) != 1 || kinds[0] != store.NotifyAVQuarantined {
		t.Fatalf("owner notifications: %v, want one av.quarantined", kinds)
	}
}

func TestAVScanCleanLeavesEverythingAlone(t *testing.T) {
	w, m := testWorker(t)
	scanner := &verdictScanner{verdict: av.Clean}
	w.WithAntivirus(scanner, 1<<20).WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	owner, node := infectedFixture(t, m)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": node.ID.String()}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		if _, gerr := tx.Node(ctx, node.ID); gerr != nil {
			t.Fatalf("a clean scan removed the file: %v", gerr)
		}
		n, cerr := tx.UnreadNotificationCount(ctx, owner.ID)
		if cerr != nil {
			return cerr
		}
		if n != 0 {
			t.Fatalf("a clean scan notified the owner %d times", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanner.scanned != 1 {
		t.Fatalf("scanned %d times, want 1", scanner.scanned)
	}
}

func TestAVScanRetriesWhenTheDaemonIsDown(t *testing.T) {
	w, m := testWorker(t)
	w.WithAntivirus(&verdictScanner{err: av.ErrScannerUnavailable}, 1<<20).
		WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	_, node := infectedFixture(t, m)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": node.ID.String()}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	pending, _, failed, err := jobCounts(t, w)
	if err != nil {
		t.Fatal(err)
	}
	if failed != 0 || pending != 1 {
		t.Fatalf("a daemon outage must be retryable: pending=%d failed=%d", pending, failed)
	}
}

func TestAVScanWithoutAScannerCompletes(t *testing.T) {
	// The deployment that turned scanning off after uploads queued jobs: the job must
	// complete with a warning, not dead-letter — the file is not infected, merely unscanned.
	w, m := testWorker(t)
	_, node := infectedFixture(t, m)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": node.ID.String()}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, failed, err := jobCounts(t, w); err != nil || failed != 0 {
		t.Fatalf("failed=%d err=%v: an unscannable job must complete, not dead-letter", failed, err)
	}
}

func TestAVScanRefusesAMalformedPayload(t *testing.T) {
	w, m := testWorker(t)
	w.WithAntivirus(&verdictScanner{verdict: av.Clean}, 0)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": "not-a-uuid"}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, failed, err := jobCounts(t, w); err != nil || failed != 1 {
		t.Fatalf("a malformed payload must dead-letter exactly once: failed=%d err=%v", failed, err)
	}
}

// scanOf reads the persisted verdict for one content address.
func scanOf(t *testing.T, m *store.Memory, hash [32]byte) store.ScanRecord {
	t.Helper()
	var rec store.ScanRecord
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		got, err := tx.BlobScan(ctx, hash)
		rec = got
		return err
	}); err != nil {
		t.Fatalf("BlobScan: %v", err)
	}
	return rec
}

// enqueueAVScan queues the shape the publish path now produces: the content identity travels
// with the node, so the verdict can be bound to the bytes.
func enqueueAVScan(t *testing.T, m *store.Memory, nodeID uuid.UUID, hash [32]byte, size int64) {
	t.Helper()
	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": nodeID.String(),
		"sha256":  hex.EncodeToString(hash[:]),
		"size":    size,
	}})
}

// TestAVScanOversizeIsSkippedNotClean is the regression for the LimitReader defect. Before the
// fix, a file above max_scan_bytes had its prefix streamed to clamd and the daemon's "stream: OK"
// for that prefix was treated as a pass for the whole file. Now the scanner is never called, and
// the record says skipped/too_large — a state the gate can refuse.
func TestAVScanOversizeIsSkippedNotClean(t *testing.T) {
	w, m := testWorker(t)
	scanner := &verdictScanner{verdict: av.Clean}
	w.WithAntivirus(scanner, 8).WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	_, node := infectedFixture(t, m)
	hash := sha256.Sum256([]byte(eicarContent))

	enqueueAVScan(t, m, node.ID, hash, int64(len(eicarContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	if scanner.scanned != 0 {
		t.Fatalf("the scanner was called %d times for an oversize file; a prefix scan is "+
			"exactly the false pass this test exists to prevent", scanner.scanned)
	}
	rec := scanOf(t, m, hash)
	if rec.State != store.ScanSkipped || rec.Reason != av.ReasonTooLarge {
		t.Fatalf("oversize verdict = %q/%q, want skipped/too_large", rec.State, rec.Reason)
	}
	if rec.Complete {
		t.Fatal("an oversize record is marked complete")
	}
}

// TestAVScanDiscardsACleanVerdictForAPrefix: even if the scanner answers clean, a read that did
// not reach the recorded size is not a verdict about this content.
func TestAVScanDiscardsACleanVerdictForAPrefix(t *testing.T) {
	w, m := testWorker(t)
	scanner := &verdictScanner{verdict: av.Clean}
	w.WithAntivirus(scanner, 1<<20).
		WithBlobScrub(blobReaderFor{data: eicarContent[:8]}, 0)
	_, node := infectedFixture(t, m)
	hash := sha256.Sum256([]byte(eicarContent))

	enqueueAVScan(t, m, node.ID, hash, int64(len(eicarContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	rec := scanOf(t, m, hash)
	if rec.State == store.ScanClean {
		t.Fatal("a scanner that saw 8 of 68 bytes produced a clean verdict for the file")
	}
	if rec.State != store.ScanSkipped || rec.Reason != scanReasonIncomplete {
		t.Fatalf("short read = %q/%q, want skipped/incomplete", rec.State, rec.Reason)
	}
}

// TestAVScanRecordsADetectionFoundInAPrefix is the regression for the reviewer's P1: a scanner that
// names a signature before the reader ends must NOT have that verdict converted into a skip. The
// bytes are a genuine prefix of the content address (the reader is bound to it), so the detection is
// real; recording it as skipped would hand the file to `unscanned_access: allow` as a pass.
func TestAVScanRecordsADetectionFoundInAPrefix(t *testing.T) {
	w, m := testWorker(t)
	// A scanner that consumes only the first bytes of the stream and answers infected: this is what
	// an engine does when it matches early, and also what a short reader produces.
	w.WithAntivirus(&prefixScanner{verdict: av.Infected, sig: "Eicar.Prefix"}, 1<<20).
		WithBlobScrub(blobReaderFor{data: eicarContent[:8]}, 0)
	owner, node := infectedFixture(t, m)
	hash := sha256.Sum256([]byte(eicarContent))

	enqueueAVScan(t, m, node.ID, hash, int64(len(eicarContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	rec := scanOf(t, m, hash)
	if rec.State != store.ScanInfected {
		t.Fatalf("a detection found in a prefix was recorded as %q/%q, not infected: under "+
			"unscanned_access=allow that file is served", rec.State, rec.Reason)
	}
	if rec.Signature != "Eicar.Prefix" {
		t.Fatalf("signature = %q, want Eicar.Prefix", rec.Signature)
	}
	if rec.Complete {
		t.Fatal("a detection from a prefix must not claim the whole file was scanned")
	}
	// The consequence still lands: the node is quarantined and the owner is told.
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		if _, gerr := tx.Node(ctx, node.ID); gerr == nil {
			t.Fatal("a detected node is still live")
		}
		n, cerr := tx.UnreadNotificationCount(ctx, owner.ID)
		if cerr != nil {
			return cerr
		}
		if n != 1 {
			t.Fatalf("notifications = %d, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAVQuarantineNotificationHidesTheSignature pins the disclosure fix: the uploader can read their
// own inbox, and a signature name tells them exactly what the engine detected.
func TestAVQuarantineNotificationHidesTheSignature(t *testing.T) {
	w, m := testWorker(t)
	w.WithAntivirus(&verdictScanner{verdict: av.Infected, sig: "Win.Test.EICAR.HSTR-1"}, 1<<20).
		WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	owner, node := infectedFixture(t, m)

	enqueue(t, m, store.Job{Kind: "av.scan", Payload: map[string]any{
		"node_id": node.ID.String()}})
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		items, _, _, lerr := tx.Notifications(ctx, owner.ID, "", 10)
		if lerr != nil {
			return lerr
		}
		if len(items) != 1 {
			t.Fatalf("want one notification, got %d", len(items))
		}
		if _, leaked := items[0].Meta["signature"]; leaked {
			t.Fatalf("the notification carries the scanner signature: %v", items[0].Meta)
		}
		if items[0].Meta["name"] != node.Name {
			t.Fatalf("the notification lost the file name: %v", items[0].Meta)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// prefixScanner reads one byte and answers: it models an engine that matches before EOF.
type prefixScanner struct {
	verdict av.Verdict
	sig     string
}

func (s *prefixScanner) Scan(ctx context.Context, r io.Reader) (av.Verdict, string, error) {
	var one [1]byte
	_, _ = r.Read(one[:])
	return s.verdict, s.sig, nil
}

// TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored pins the reviewer's P2: the skip/error
// writers used to discard the store error, so a job "succeeded" while the verdict that makes its
// work visible was never written. The job loop claims jobs inside a transaction, so a store that
// is broken for the whole pass never reaches the scanner; the seam that decides the outcome is the
// mark helper, and it must report the failure for the caller to return.
func TestAVScanDoesNotCompleteWhenTheVerdictCannotBeStored(t *testing.T) {
	w, m := testWorker(t)
	hash := sha256.Sum256([]byte(eicarContent))

	m.BreakForTest()
	serr := w.markSkipped(context.Background(), hash, 10, av.ReasonTooLarge)
	merr := w.markError(context.Background(), hash, 10, errors.New("boom"))
	m.UnbreakForTest()

	if serr == nil {
		t.Fatal("markSkipped swallowed the store error; the job would complete with no verdict written")
	}
	if merr == nil {
		t.Fatal("markError swallowed the store error; the job would complete with no verdict written")
	}
}

// TestAVScanWorksOnTheTreeLayout: the tree layout has no hash-addressed reader, so the old worker
// logged and completed. The node reader is the fix; this proves a tree-style deployment reaches
// the scanner and records a real verdict.
func TestAVScanWorksOnTheTreeLayout(t *testing.T) {
	w, m := testWorker(t)
	scanner := &verdictScanner{verdict: av.Clean}
	w.WithAntivirus(scanner, 1<<20).
		WithNodeContent(nodeContentFor{data: eicarContent})
	_, node := infectedFixture(t, m)
	hash := sha256.Sum256([]byte(eicarContent))

	enqueueAVScan(t, m, node.ID, hash, int64(len(eicarContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	if scanner.scanned != 1 {
		t.Fatalf("tree-layout scan called the scanner %d times, want 1", scanner.scanned)
	}
	rec := scanOf(t, m, hash)
	if rec.State != store.ScanClean || !rec.Complete {
		t.Fatalf("tree-layout verdict = %q complete=%v, want clean/true", rec.State, rec.Complete)
	}
}

// nodeContentFor is the layout-generic reader a tree deployment wires.
type nodeContentFor struct{ data string }

func (n nodeContentFor) OpenNode(ctx context.Context, node store.Node) (io.ReadSeekCloser, error) {
	return nopCloser{strings.NewReader(n.data)}, nil
}

// hashContentReader serves bytes by content address, so a test can model two revisions at once.
type hashContentReader map[[32]byte]string

func (h hashContentReader) Open(ctx context.Context, sum blob.Hash) (io.ReadSeekCloser, error) {
	data, ok := h[sum]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return nopCloser{strings.NewReader(data)}, nil
}

// TestAVScanVerdictDoesNotFollowANodeOntoNewBytes is the overwrite race.
//
// The job names the OLD content; the node has already been overwritten with new bytes. The
// scanner's infected verdict must be recorded against the old hash and must NOT trash the node,
// because the node no longer points at those bytes. Before the fix the payload was only a node
// id, so this sequence quarantined whatever content happened to be current.
func TestAVScanVerdictDoesNotFollowANodeOntoNewBytes(t *testing.T) {
	w, m := testWorker(t)
	oldContent := eicarContent
	newContent := "replacement, not the scanned bytes"
	oldSum := sha256.Sum256([]byte(oldContent))
	newSum := sha256.Sum256([]byte(newContent))

	// The node points at the NEW bytes; the job names the OLD ones and the blob reader can still
	// serve them (the old revision is now a version).
	owner, node := infectedFixture(t, m)
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		_, err := tx.UpdateFile(ctx, store.UpdateFile{
			NodeID: node.ID, Size: int64(len(newContent)), Mime: "text/plain", ETag: "new",
			BlobID: m.BlobIDFor(ctx, newSum, int64(len(newContent))), BlobHash: newSum,
			KeepVersion: true,
		})
		_ = owner
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w.WithAntivirus(&verdictScanner{verdict: av.Infected, sig: "Old.Revision"},
		1<<20).WithBlobScrub(hashContentReader{oldSum: oldContent}, 0)

	enqueueAVScan(t, m, node.ID, oldSum, int64(len(oldContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The old content is infected and blocked globally.
	if rec := scanOf(t, m, oldSum); rec.State != store.ScanInfected {
		t.Fatalf("old content verdict = %q, want infected", rec.State)
	}
	// The node's current revision was never judged and must still be live.
	var live store.Node
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		got, err := tx.Node(ctx, node.ID)
		live = got
		return err
	}); err != nil {
		t.Fatalf("the node was trashed for a verdict about different bytes: %v", err)
	}
	if live.BlobID == nil {
		t.Fatal("the live node lost its content")
	}
	raw, err := func() ([]byte, error) {
		var out []byte
		err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			got, gerr := tx.BlobHash(ctx, *live.BlobID)
			out = got
			return gerr
		})
		return out, err
	}()
	if err != nil || hex.EncodeToString(raw) != hex.EncodeToString(newSum[:]) {
		t.Fatalf("the live node's content changed: %x err=%v", raw, err)
	}
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		if _, gerr := tx.BlobScan(ctx, newSum); !errors.Is(gerr, store.ErrNotFound) {
			t.Fatalf("a verdict leaked onto the new content: %v", gerr)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAVScanErrorIsPersistedAndRetryable: a daemon outage must leave a state the gate refuses,
// not a silent gap that reads as "never scanned" forever.
func TestAVScanErrorIsPersistedAndRetryable(t *testing.T) {
	w, m := testWorker(t)
	w.WithAntivirus(&verdictScanner{err: av.ErrScannerUnavailable}, 1<<20).
		WithBlobScrub(blobReaderFor{data: eicarContent}, 0)
	_, node := infectedFixture(t, m)
	hash := sha256.Sum256([]byte(eicarContent))

	enqueueAVScan(t, m, node.ID, hash, int64(len(eicarContent)))
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatal(err)
	}

	rec := scanOf(t, m, hash)
	if rec.State != store.ScanError {
		t.Fatalf("outage verdict = %q, want error", rec.State)
	}
	if pending, _, _, jerr := jobCounts(t, w); jerr != nil || pending == 0 {
		t.Fatalf("the job did not remain pending for a retry: pending=%d err=%v", pending, jerr)
	}
}
