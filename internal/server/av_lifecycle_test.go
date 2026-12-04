package server_test

// End-to-end content-security tests (Phase 0 audit remediation).
//
// These drive the real HTTP surface against the in-memory store: an upload must queue a scan for
// its CONTENT, a read before the verdict must be refused, a clean verdict must open the read, and
// an infected verdict must close every route that serves bytes — including a version of the same
// file whose bytes are clean.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/config"
	"github.com/EdisonJwa/newCloud/internal/server"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// newAVHarness builds the ordinary harness with scanning enabled and a deny-by-default gate.
func newAVHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarnessTuned(t, func(c *config.Config) {
		c.AV.Enabled = true
		c.AV.UnscannedAccess = "deny"
		c.AV.OversizeAccess = "deny"
	}, func(d *server.Deps) {
		d.Gate = av.NewGate(d.Meta, av.Policy{
			Enabled: true, OnUnscanned: av.AccessDeny, OnOversize: av.AccessDeny,
		})
	})
	return h
}

func contentHash(s string) [32]byte { return sha256.Sum256([]byte(s)) }

func nodeHash(t *testing.T, h *harness, node store.Node) [32]byte {
	t.Helper()
	var out [32]byte
	if node.BlobID == nil {
		t.Fatal("the node has no content address")
	}
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		raw, err := tx.BlobHash(ctx, *node.BlobID)
		if err != nil {
			return err
		}
		copy(out[:], raw)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func setScan(t *testing.T, h *harness, node store.Node, state store.ScanState, sig string) {
	t.Helper()
	hash := nodeHash(t, h, node)
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: node.Size, State: state, Signature: sig,
			Complete:     state == store.ScanClean || state == store.ScanInfected,
			ScannedBytes: node.Size, Engine: "test",
			// Tests need to move a hash between states; production writes are monotonic.
			Override: true,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func scanState(t *testing.T, h *harness, hash [32]byte) store.ScanState {
	t.Helper()
	var state store.ScanState
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, err := tx.BlobScan(ctx, hash)
		state = rec.State
		return err
	}); err != nil {
		t.Fatalf("BlobScan: %v", err)
	}
	return state
}

// TestUploadQueuesAScanForTheContent proves the upload path records the content identity and the
// pending state in the same commit as the file. A job that names only the node is the defect this
// replaces: it cannot say which bytes it is about.
func TestUploadQueuesAScanForTheContent(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "queued.txt", "scan me")
	hash := nodeHash(t, h, node)

	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("upload verdict = %q, want pending", state)
	}

	found := false
	for _, job := range h.meta.Jobs() {
		if job.Kind != "av.scan" {
			continue
		}
		if got, _ := job.Payload["sha256"].(string); got != hexString(hash) {
			continue
		}
		switch size := job.Payload["size"].(type) {
		case float64:
			if int64(size) != node.Size {
				t.Fatalf("scan job size = %v, want %d", size, node.Size)
			}
		case int64:
			if size != node.Size {
				t.Fatalf("scan job size = %v, want %d", size, node.Size)
			}
		default:
			t.Fatalf("scan job size has type %T", job.Payload["size"])
		}
		if id, _ := job.Payload["node_id"].(string); id != node.ID.String() {
			t.Fatalf("scan job node = %v, want %s", job.Payload["node_id"], node.ID)
		}
		found = true
	}
	if !found {
		t.Fatal("the upload committed no av.scan job for its content hash")
	}
}

func hexString(hash [32]byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 64)
	for i, b := range hash {
		out[i*2] = digits[b>>4]
		out[i*2+1] = digits[b&0xf]
	}
	return string(out)
}

// TestDownloadIsRefusedUntilClean is the user-facing half of the lifecycle.
func TestDownloadIsRefusedUntilClean(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "pending.txt", "not yet judged")

	resp := h.do(http.MethodGet, "/api/files/download?path=pending.txt", nil, nil)
	body := readBody(resp)
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("a pending download answered %d (%s), want 423", resp.StatusCode, body)
	}
	if !strings.Contains(body, "scan_pending") {
		t.Fatalf("the refusal does not name the scan state: %s", body)
	}

	setScan(t, h, node, store.ScanClean, "")
	resp = h.do(http.MethodGet, "/api/files/download?path=pending.txt", nil, nil)
	body = readBody(resp)
	if resp.StatusCode != http.StatusOK || body != "not yet judged" {
		t.Fatalf("after a clean verdict: %d %q", resp.StatusCode, body)
	}
}

// TestInfectedContentAndItsVersionsAreBlockedByHash: the verdict belongs to the bytes. An
// infected current revision blocks the file; a clean historical revision stays readable; making
// that revision infected blocks the version route too.
func TestInfectedContentAndItsVersionsAreBlockedByHash(t *testing.T) {
	h := newAVHarness(t)
	v1 := h.uploadFile(t, "history.txt", "version one")
	setScan(t, h, v1, store.ScanClean, "")

	v2 := h.uploadFile(t, "history.txt", "version two")
	setScan(t, h, v2, store.ScanInfected, "Test.EICAR")

	resp := h.do(http.MethodGet, "/api/files/download?path=history.txt", nil, nil)
	body := readBody(resp)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "content_blocked") {
		t.Fatalf("infected current revision: %d %s, want 409 content_blocked", resp.StatusCode, body)
	}

	resp = h.do(http.MethodGet, "/api/files/version?path=history.txt&version=1", nil, nil)
	body = readBody(resp)
	if resp.StatusCode != http.StatusOK || body != "version one" {
		t.Fatalf("clean version 1: %d %q, want 200 with its own bytes", resp.StatusCode, body)
	}

	setScan(t, h, v1, store.ScanInfected, "Test.EICAR")
	resp = h.do(http.MethodGet, "/api/files/version?path=history.txt&version=1", nil, nil)
	body = readBody(resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("infected version 1: %d %s, want 409", resp.StatusCode, body)
	}
}

// TestWebDAVPutQueuesAndRespectsTheGate: WebDAV used to be the write path with no scan job and
// the read path with no gate.
func TestWebDAVPutQueuesAndRespectsTheGate(t *testing.T) {
	h := newAVHarness(t)
	secret := h.appPassword(t)
	const content = "uploaded over webdav"

	req, err := http.NewRequest(http.MethodPut, h.srv.URL+"/dav/"+h.user.Username+"/dav.txt",
		strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(h.user.Username, secret)
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("WebDAV PUT: %d", resp.StatusCode)
	}

	hash := contentHash(content)
	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("WebDAV PUT verdict = %q, want pending", state)
	}
	found := false
	for _, job := range h.meta.Jobs() {
		if job.Kind != "av.scan" {
			continue
		}
		if got, _ := job.Payload["sha256"].(string); got == hexString(hash) {
			found = true
		}
	}
	if !found {
		t.Fatal("WebDAV PUT committed no scan job")
	}

	// The download side of the same surface.
	req, _ = http.NewRequest(http.MethodGet, h.srv.URL+"/dav/"+h.user.Username+"/dav.txt", nil)
	req.SetBasicAuth(h.user.Username, secret)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("WebDAV GET of pending content: %d, want 423", resp.StatusCode)
	}
}

// TestDropBoxUploadQueuesAScan: anonymous uploads are the least trusted writes in the product and
// were the ones with no scan at all.
func TestDropBoxUploadQueuesAScan(t *testing.T) {
	h := newAVHarness(t)

	resp := h.do(http.MethodPost, "/api/shares",
		strings.NewReader(`{"path":"/","kind":"request"}`), nil)
	body := readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create drop box: %d %s", resp.StatusCode, body)
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Token == "" {
		t.Fatalf("drop box token: %v %s", err, body)
	}

	const content = "dropped anonymously"
	mb := multipartBody(t, "", "drop.txt", content)
	resp = h.do(http.MethodPost, "/s/"+created.Token+"/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	body = readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("drop-box upload: %d %s", resp.StatusCode, body)
	}

	hash := contentHash(content)
	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("drop-box verdict = %q, want pending", state)
	}
	found := false
	for _, job := range h.meta.Jobs() {
		if job.Kind != "av.scan" {
			continue
		}
		if got, _ := job.Payload["sha256"].(string); got == hexString(hash) {
			found = true
		}
	}
	if !found {
		t.Fatal("the drop-box upload committed no scan job")
	}
}

// TestShareDownloadRespectsTheGate: a public link is the route most likely to hand bytes to
// someone outside the organisation, so it asks the same question as the authenticated route.
func TestShareDownloadRespectsTheGate(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "shared-pending.txt", "link bytes")

	resp := h.do(http.MethodPost, "/api/shares",
		strings.NewReader(`{"path":"shared-pending.txt","kind":"link"}`), nil)
	body := readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create share: %d %s", resp.StatusCode, body)
	}
	var created struct {
		Token string `json:"token"`
		Share struct {
			ID string `json:"id"`
		} `json:"share"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Token == "" {
		t.Fatalf("share token: %v %s", err, body)
	}

	resp = h.do(http.MethodGet, "/s/"+created.Token+"/download", nil, nil)
	body = readBody(resp)
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("pending share download: %d %s, want 423", resp.StatusCode, body)
	}

	setScan(t, h, node, store.ScanClean, "")
	resp = h.do(http.MethodGet, "/s/"+created.Token+"/download", nil, nil)
	body = readBody(resp)
	if resp.StatusCode != http.StatusOK || body != "link bytes" {
		t.Fatalf("clean share download: %d %q", resp.StatusCode, body)
	}
}

// TestAdminRescanAdoptsContentWithNoVerdict is the reviewer's second-pass P1.
//
// Content that existed before scanning was enabled has a blob and no content_scans row. That is the
// single case the rescan endpoint exists for, and a backend that answered "not found" from the
// reset would abort the transaction and make the request 404 — queueing nothing, for exactly the
// content that needs a scan.
func TestAdminRescanAdoptsContentWithNoVerdict(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "preexisting.txt", "uploaded before scanning existed")
	hash := nodeHash(t, h, node)
	admin, _ := h.adminClient(t)

	// Model a deployment that enabled scanning after the file was published: the upload's pending
	// row is gone. The memory backend can only reach that state through an explicit reset, so the
	// handler-level assertion is that a reset of a missing row is not an error.
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		changed, rerr := tx.ResetBlobScan(ctx, hash)
		if rerr != nil {
			return rerr
		}
		_ = changed
		return nil
	}); err != nil {
		t.Fatalf("resetting a verdict must not fail: %v", err)
	}

	status, out := adminDo(t, h, admin, http.MethodPost, "/api/admin/av/rescan",
		map[string]any{"node_id": node.ID.String()})
	if status != http.StatusOK {
		t.Fatalf("rescan of content with no verdict = %d (%v), want 200: this is the case the "+
			"endpoint exists for", status, out)
	}
	if queued, _ := out["queued"].(float64); queued != 1 {
		t.Fatalf("rescan queued %v, want 1", out["queued"])
	}
	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("after rescan state=%q, want pending", state)
	}
}

// TestAdminRescanRerunsACleanVerdict pins the reviewer's P2: a rescan used to write `pending` over a
// clean row, monotonicity dropped the write, the job settled on the old verdict, and the endpoint
// still counted the file as queued. A signature-database update could never be applied.
func TestAdminRescanRerunsACleanVerdict(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "rescan.txt", "already judged")
	hash := nodeHash(t, h, node)
	admin, _ := h.adminClient(t)

	// Pretend the old engine passed this content.
	setScan(t, h, node, store.ScanClean, "")
	if state := scanState(t, h, hash); state != store.ScanClean {
		t.Fatalf("fixture state = %q, want clean", state)
	}

	status, out := adminDo(t, h, admin, http.MethodPost, "/api/admin/av/rescan",
		map[string]any{"node_id": node.ID.String()})
	if status != http.StatusOK {
		t.Fatalf("rescan: %d %v", status, out)
	}

	// The verdict must be back to pending, or the queued job settles on the old pass and the
	// scanner never runs again.
	if state := scanState(t, h, hash); state != store.ScanPending {
		t.Fatalf("after rescan state=%q, want pending: a clean verdict was not reset, so the "+
			"queued job will settle on it and never re-run the engine", state)
	}
}

// TestAdminRescanDoesNotCountAnInfectedFile: infected is not resettable, so reporting it as queued
// would claim work the queue cannot do. The release endpoint is the way through.
func TestAdminRescanDoesNotCountAnInfectedFile(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "infected.txt", "already condemned")
	hash := nodeHash(t, h, node)
	admin, _ := h.adminClient(t)

	setScan(t, h, node, store.ScanInfected, "Test.EICAR")

	status, out := adminDo(t, h, admin, http.MethodPost, "/api/admin/av/rescan",
		map[string]any{"node_id": node.ID.String()})
	if status != http.StatusOK {
		t.Fatalf("rescan: %d %v", status, out)
	}
	if queued, _ := out["queued"].(float64); queued != 0 {
		t.Fatalf("an infected file was counted as queued for rescan: %v", out)
	}
	if state := scanState(t, h, hash); state != store.ScanInfected {
		t.Fatalf("an infected verdict was reset by a rescan: %q", state)
	}
}

// TestAdminAVStatusRescanAndRelease covers the operator surface: the posture is visible, a scan can
// be re-driven, and a false positive can be released only when the verdict actually is infected.
func TestAdminAVStatusRescanAndRelease(t *testing.T) {
	h := newAVHarness(t)
	node := h.uploadFile(t, "admin-av.txt", "operator surface")
	hash := nodeHash(t, h, node)
	admin, _ := h.adminClient(t)

	status, out := adminDo(t, h, admin, http.MethodGet, "/api/admin/av", nil)
	if status != http.StatusOK {
		t.Fatalf("status: %d %v", status, out)
	}
	if enabled, _ := out["enabled"].(bool); !enabled {
		t.Fatalf("status does not report scanning as enabled: %v", out)
	}
	if _, ok := out["counts"]; !ok {
		t.Fatalf("status has no counts: %v", out)
	}

	status, out = adminDo(t, h, admin, http.MethodPost, "/api/admin/av/rescan",
		map[string]any{"node_id": node.ID.String()})
	if status != http.StatusOK {
		t.Fatalf("rescan: %d %v", status, out)
	}
	if queued, _ := out["queued"].(float64); queued != 1 {
		t.Fatalf("rescan queued %v, want 1", out["queued"])
	}

	// A clean verdict is not a false positive: release refuses it.
	status, out = adminDo(t, h, admin, http.MethodPost, "/api/admin/av/release",
		map[string]any{"sha256": hexString(hash), "reason": "test"})
	if status != http.StatusConflict {
		t.Fatalf("releasing a clean verdict: %d %v, want 409", status, out)
	}

	setScan(t, h, node, store.ScanInfected, "Test.EICAR")
	resp := h.do(http.MethodGet, "/api/files/download?path=admin-av.txt", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("infected download before release: %d", resp.StatusCode)
	}

	status, out = adminDo(t, h, admin, http.MethodPost, "/api/admin/av/release",
		map[string]any{"sha256": hexString(hash), "reason": "verified false positive"})
	if status != http.StatusOK {
		t.Fatalf("release: %d %v", status, out)
	}
	if state := scanState(t, h, hash); state != store.ScanClean {
		t.Fatalf("after release state=%q, want clean", state)
	}
	resp = h.do(http.MethodGet, "/api/files/download?path=admin-av.txt", nil, nil)
	body := readBody(resp)
	if resp.StatusCode != http.StatusOK || body != "operator surface" {
		t.Fatalf("download after release: %d %q", resp.StatusCode, body)
	}
}
