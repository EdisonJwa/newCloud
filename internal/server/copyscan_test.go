package server_test

// A copy is a write, and writes queue scans.
//
// The verdict is keyed by SHA-256, so copied bytes normally inherit the source's verdict and a new
// job would be redundant. The case inheritance does not cover is content with no live verdict: a
// scan that was skipped (uploaded while the scanner was down), or an address the queue never saw.
// Under `unscanned_access: allow` a skip is served, so without a job such content would stay
// unscanned forever. The reviewer named this; these tests pin the fix.

import (
	"net/http"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/config"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// scanJobsFor counts the queued av.scan jobs that name one content address.
func scanJobsFor(h *harness, hash [32]byte) int {
	want := hexString(hash)
	n := 0
	for _, job := range h.meta.Jobs() {
		if job.Kind != "av.scan" {
			continue
		}
		if got, _ := job.Payload["sha256"].(string); got == want {
			n++
		}
	}
	return n
}

// TestBatchCopyRequeuesUnscannedContent: content whose scan was skipped must be re-queued by a copy.
// A skip is not a verdict, and under an allow-unscanned posture it is served, so the copy is the last
// chance to get a real answer.
func TestBatchCopyRequeuesUnscannedContent(t *testing.T) {
	h := newHarnessTuned(t, func(c *config.Config) {
		c.AV.Enabled = true
		c.AV.UnscannedAccess = "allow"
		c.AV.OversizeAccess = "allow"
	}, nil)
	h.uploadFile(t, "legacy.txt", "bytes nobody actually scanned")
	src := h.resolveNode(t, "legacy.txt")
	hash := nodeHash(t, h, src)

	// The state a scan leaves behind when the daemon was unavailable at upload time.
	setScan(t, h, src, store.ScanSkipped, "no_scanner")
	if state := scanState(t, h, hash); state != store.ScanSkipped {
		t.Fatalf("fixture state = %q, want skipped", state)
	}
	before := scanJobsFor(h, hash)

	status, out := postBatch(t, h, map[string]any{
		"op":    "copy",
		"items": []map[string]string{{"from": "legacy.txt", "to": "copy.txt"}},
	})
	if status != http.StatusOK {
		t.Fatalf("copy: want 200, got %d (%v)", status, out)
	}

	// The state transition IS the evidence: only EnqueueScan writes `pending` on this path, so a
	// skipped row that is pending afterwards means the copy re-queued it. Counting jobs would be a
	// weaker check — the dedupe key legitimately collapses this enqueue onto the upload's own
	// outstanding job, leaving the count unchanged.
	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("after copying unscanned content the verdict is %q, want pending: a skipped row "+
			"is served under unscanned_access=allow, so this content would never be scanned", state)
	}
	_ = before
}

// TestBatchCopyInheritsACleanVerdict: the common case keeps working, and the copy is readable
// because the verdict follows the hash rather than the node.
func TestBatchCopyInheritsACleanVerdict(t *testing.T) {
	h := newAVHarness(t)
	h.uploadFile(t, "scanned.txt", "already clean bytes")
	src := h.resolveNode(t, "scanned.txt")
	setScan(t, h, src, store.ScanClean, "")

	status, out := postBatch(t, h, map[string]any{
		"op":    "copy",
		"items": []map[string]string{{"from": "scanned.txt", "to": "scanned-copy.txt"}},
	})
	if status != http.StatusOK {
		t.Fatalf("copy: want 200, got %d (%v)", status, out)
	}
	if code, body := downloadText(t, h, "scanned-copy.txt"); code != http.StatusOK || body != "already clean bytes" {
		t.Fatalf("the copy of clean content: %d %q", code, body)
	}
}
