package server_test

// End-to-end content-security against a REAL ClamAV daemon (CS-02).
//
// The other AV tests use a fake scanner, which proves the server's decisions but not that the
// INSTREAM client and a real clamd agree about a real file through a real route. These publish
// EICAR over the surfaces that actually carry bytes and run the real worker against the real
// daemon, then ask the HTTP read routes what they answer.
//
// Gated on TEST_CLAMD_ADDR; with REQUIRE_INTEGRATION set, a missing daemon is a failure rather
// than a skip, so a broken CI service container cannot turn the gate green.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/av"
	"github.com/EdisonJwa/newCloud/internal/config"
	"github.com/EdisonJwa/newCloud/internal/server"
	"github.com/EdisonJwa/newCloud/internal/store"
	"github.com/EdisonJwa/newCloud/internal/worker"
)

// liveClamd builds a harness whose gate is deny-by-default and whose worker talks to the real
// daemon. The worker is returned unwired to the server's job loop on purpose: this test drives it
// itself so a failure names the scan rather than an unrelated background duty.
func liveClamd(t *testing.T) (*harness, *worker.Worker) {
	t.Helper()
	addr := os.Getenv("TEST_CLAMD_ADDR")
	if addr == "" {
		if os.Getenv("REQUIRE_INTEGRATION") != "" {
			t.Fatal("REQUIRE_INTEGRATION is set but TEST_CLAMD_ADDR is empty: the live ClamAV " +
				"end-to-end gate would skip. Fix the daemon rather than this assertion.")
		}
		t.Skip("TEST_CLAMD_ADDR not set; skipping live ClamAV end-to-end tests")
	}

	h := newHarnessTuned(t, func(c *config.Config) {
		c.AV.Enabled = true
		c.AV.UnscannedAccess = "deny"
		c.AV.OversizeAccess = "deny"
	}, func(d *server.Deps) {
		d.Gate = av.NewGate(d.Meta, av.Policy{
			Enabled: true, OnUnscanned: av.AccessDeny, OnOversize: av.AccessDeny,
		})
	})

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := worker.New(h.meta, log)
	w.WithAntivirus(av.NewClamd(addr, 60*time.Second), 100<<20)
	if h.blobs != nil {
		w.WithBlobScrub(h.blobs, 0)
	}
	w.WithNodeContent(server.NewContentReader(h.content, server.PathOfNodeForIndex(h.meta)))
	return h, w
}

// drain runs one ProcessJobs pass. The batch covers every job the publish queued (scan and
// index), which is what these tests need; a second pass would only be needed for jobs enqueued
// by the first, which neither handler does.
func drain(t *testing.T, w *worker.Worker) {
	t.Helper()
	if _, err := w.ProcessJobs(context.Background()); err != nil {
		t.Fatalf("process jobs: %v", err)
	}
}

// TestLiveClamAVQuarantinesEICARAcrossTheWritePaths is the central integration claim: a real
// daemon detects a real signature, the worker records it, and every read surface refuses.
func TestLiveClamAVQuarantinesEICARAcrossTheWritePaths(t *testing.T) {
	h, w := liveClamd(t)

	// REST multipart upload.
	mb := multipartBody(t, "", "eicar-rest.txt", eicarText)
	resp := h.do(http.MethodPost, "/api/files/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	// Before the scan runs, the default posture refuses the read.
	resp = h.do(http.MethodGet, "/api/files/download?path=eicar-rest.txt", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("download before the verdict = %d, want 423", resp.StatusCode)
	}

	drain(t, w)

	// After the real daemon named the signature the node is in the trash, so the path no longer
	// resolves: 404 is the quarantine. What must NOT happen is a 200 with the bytes.
	resp = h.do(http.MethodGet, "/api/files/download?path=eicar-rest.txt", nil, nil)
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("download after detection served the bytes: %d", resp.StatusCode)
	}
	if strings.Contains(body, "EICAR") || strings.Contains(body, "Eicar") {
		t.Fatalf("the refusal names the signature: %s", body)
	}
	// The verdict is the durable part: it follows the hash even though the node moved. This is
	// what blocks a deduplicated copy, a version, or a restore from the trash.
	sum := sha256.Sum256([]byte(eicarText))
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, rerr := tx.BlobScan(ctx, sum)
		if rerr != nil {
			return rerr
		}
		if rec.State != store.ScanInfected {
			t.Fatalf("verdict after the real daemon named a signature = %q, want infected", rec.State)
		}
		if rec.Signature == "" {
			t.Fatal("the persisted verdict names no signature")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The owner was told, without the signature.
	var notified bool
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		items, _, _, err := tx.Notifications(ctx, h.user.ID, "", 10)
		for _, n := range items {
			if n.Kind != store.NotifyAVQuarantined {
				continue
			}
			notified = true
			if _, leaked := n.Meta["signature"]; leaked {
				t.Fatalf("the quarantine notification carries the signature: %v", n.Meta)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !notified {
		t.Fatal("the owner was not notified of the quarantine")
	}
}

// TestLiveClamAVPassesCleanContent: the same route, same daemon, a benign file stays readable.
func TestLiveClamAVPassesCleanContent(t *testing.T) {
	h, w := liveClamd(t)
	mb := multipartBody(t, "", "clean-rest.txt", strings.Repeat("benign content\n", 1000))
	resp := h.do(http.MethodPost, "/api/files/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	drain(t, w)

	resp = h.do(http.MethodGet, "/api/files/download?path=clean-rest.txt", nil, nil)
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download of clean content = %d (%s), want 200", resp.StatusCode, body)
	}
	if !strings.HasPrefix(body, "benign content") {
		t.Fatalf("body = %q", body)
	}
}

// TestLiveClamAVQuarantinesThroughWebDAV: the same guarantee through the sync surface.
func TestLiveClamAVQuarantinesThroughWebDAV(t *testing.T) {
	h, w := liveClamd(t)

	secret := h.appPassword(t)
	resp := h.davRequestAs(t, secret, "PUT", "eicar-dav.txt", strings.NewReader(eicarText))
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("WebDAV PUT: %d", resp.StatusCode)
	}

	drain(t, w)

	// 409 (infected, still resolvable through the trash-inclusive DAV path) or 404 (gone) both
	// mean the bytes were not served; 200 would be the failure.
	resp = h.davRequestAs(t, secret, http.MethodGet, "eicar-dav.txt", nil)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("WebDAV GET after detection = 200, want a refusal")
	}
}

// eicarText is the standard harmless antivirus test string.
const eicarText = "X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"

// TestLiveClamAVQuarantinesThroughTus drives the tus path against the real daemon: creation,
// PATCH, real worker, then the read gate. The in-memory tests prove the enqueue; this proves the
// bytes the daemon judged are the ones the tus path published.
func TestLiveClamAVQuarantinesThroughTus(t *testing.T) {
	h, w := liveClamd(t)

	create := h.do(http.MethodPost, "/api/files/tus", nil, map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Length": fmt.Sprint(len(eicarText)),
		"Upload-Metadata": tusMetadata(map[string]string{
			"filename": "eicar-tus.txt", "destination": "",
		}),
	})
	create.Body.Close()
	if create.StatusCode != http.StatusCreated {
		t.Fatalf("tus create: %d", create.StatusCode)
	}
	location := create.Header.Get("Location")
	if location == "" {
		t.Fatal("tus create returned no Location")
	}
	patch := h.do(http.MethodPatch, location, strings.NewReader(eicarText), map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Offset": "0",
		"Content-Type":  "application/offset+octet-stream",
	})
	patch.Body.Close()
	if patch.StatusCode != http.StatusNoContent && patch.StatusCode != http.StatusCreated {
		t.Fatalf("tus patch: %d", patch.StatusCode)
	}

	// Before the real scan the default posture refuses.
	resp := h.do(http.MethodGet, "/api/files/download?path=eicar-tus.txt", nil, nil)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("tus upload was downloadable before a verdict")
	}

	drain(t, w)
	sum := sha256.Sum256([]byte(eicarText))
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, rerr := tx.BlobScan(ctx, sum)
		if rerr != nil {
			return rerr
		}
		if rec.State != store.ScanInfected {
			t.Fatalf("tus content verdict = %q, want infected", rec.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp = h.do(http.MethodGet, "/api/files/download?path=eicar-tus.txt", nil, nil)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("tus upload was downloadable after the real daemon detected it")
	}
}

// TestLiveClamAVQuarantinesOnTheTreeLayout runs the same end-to-end with the path-addressed layout,
// which reaches the scanner through the node reader rather than a blob address.
func TestLiveClamAVQuarantinesOnTheTreeLayout(t *testing.T) {
	addr := os.Getenv("TEST_CLAMD_ADDR")
	if addr == "" {
		if os.Getenv("REQUIRE_INTEGRATION") != "" {
			t.Fatal("REQUIRE_INTEGRATION is set but TEST_CLAMD_ADDR is empty: the tree-layout " +
				"live gate would skip")
		}
		t.Skip("TEST_CLAMD_ADDR not set")
	}
	h := harnessOnTuned(t, "tree", func(c *config.Config) {
		c.AV.Enabled = true
		c.AV.UnscannedAccess = "deny"
		c.AV.OversizeAccess = "deny"
	}, func(d *server.Deps) {
		d.Gate = av.NewGate(d.Meta, av.Policy{
			Enabled: true, OnUnscanned: av.AccessDeny, OnOversize: av.AccessDeny,
		})
	})
	w := worker.New(h.meta, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.WithAntivirus(av.NewClamd(addr, 60*time.Second), 100<<20)
	w.WithNodeContent(server.NewContentReader(h.content, server.PathOfNodeForIndex(h.meta)))

	mb := multipartBody(t, "", "eicar-tree.txt", eicarText)
	resp := h.do(http.MethodPost, "/api/files/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}
	drain(t, w)

	sum := sha256.Sum256([]byte(eicarText))
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, rerr := tx.BlobScan(ctx, sum)
		if rerr != nil {
			return rerr
		}
		if rec.State != store.ScanInfected {
			t.Fatalf("tree-layout verdict = %q, want infected", rec.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp = h.do(http.MethodGet, "/api/files/download?path=eicar-tree.txt", nil, nil)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("tree-layout infected file was downloadable")
	}
}

// TestLiveClamAVZIPPreflightUsesTheScanVerdict: a ZIP is a way to take many bytes at once, so the
// archive preflight must consult the same verdicts. Before the real scan the request is refused
// with 423; after the daemon detects the file, the archive must never contain it.
func TestLiveClamAVZIPPreflightUsesTheScanVerdict(t *testing.T) {
	h, w := liveClamd(t)
	h.mkdir(t, "zipbox")
	mb := multipartBody(t, "zipbox", "eicar-zip.txt", eicarText)
	resp := h.do(http.MethodPost, "/api/files/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	zipURL := "/api/files/zip?path=" + url.QueryEscape("zipbox")
	resp = h.do(http.MethodGet, zipURL, nil, nil)
	pre := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusLocked {
		t.Fatalf("ZIP before the verdict = %d (%s), want 423", resp.StatusCode, pre)
	}

	drain(t, w)

	resp = h.do(http.MethodGet, zipURL, nil, nil)
	post := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK && strings.Contains(post, "EICAR") {
		t.Fatal("the archive contains the quarantined file")
	}
}

// TestLiveClamAVQuarantinesADropBoxUpload: an anonymous drop-box upload is the least trusted write
// in the product; the real daemon's verdict must reach it and block the bytes.
func TestLiveClamAVQuarantinesADropBoxUpload(t *testing.T) {
	h, w := liveClamd(t)
	resp := h.do(http.MethodPost, "/api/shares",
		strings.NewReader(`{"path":"/","kind":"request"}`), nil)
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create drop box: %d %s", resp.StatusCode, body)
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Token == "" {
		t.Fatalf("drop box token: %v %s", err, body)
	}

	mb := multipartBody(t, "", "eicar-drop.txt", eicarText)
	resp = h.do(http.MethodPost, "/s/"+created.Token+"/upload", mb,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + mb.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("drop-box upload: %d", resp.StatusCode)
	}

	drain(t, w)
	sum := sha256.Sum256([]byte(eicarText))
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, rerr := tx.BlobScan(ctx, sum)
		if rerr != nil {
			return rerr
		}
		if rec.State != store.ScanInfected {
			t.Fatalf("drop-box verdict = %q, want infected", rec.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestLiveClamAVCopyInheritsTheVerdict: COPY is a write the product supports server-side. The copy
// shares the content address, so the real detection must block both nodes, not only the uploaded one.
func TestLiveClamAVCopyInheritsTheVerdict(t *testing.T) {
	h, w := liveClamd(t)
	upload := multipartBody(t, "", "eicar-copy-src.txt", eicarText)
	resp := h.do(http.MethodPost, "/api/files/upload", upload,
		map[string]string{"Content-Type": "multipart/form-data; boundary=" + upload.Boundary()})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}

	status, out := postBatch(t, h, map[string]any{
		"op":    "copy",
		"items": []map[string]string{{"from": "eicar-copy-src.txt", "to": "eicar-copy-dst.txt"}},
	})
	if status != http.StatusOK {
		t.Fatalf("copy: %d %v", status, out)
	}

	drain(t, w)

	// The copy's node is trashed by the same hash verdict (both name the same bytes), so neither
	// path serves them.
	for _, path := range []string{"eicar-copy-src.txt", "eicar-copy-dst.txt"} {
		resp = h.do(http.MethodGet, "/api/files/download?path="+url.QueryEscape(path), nil, nil)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("copy path %q was downloadable after detection", path)
		}
	}
}

// TestLiveClamAVQuarantinesALegacyResumableUpload: the deprecated resumable protocol is still a
// publish path and still carries bytes, so the real daemon's verdict must apply to it too.
func TestLiveClamAVQuarantinesALegacyResumableUpload(t *testing.T) {
	h, w := liveClamd(t)
	resp := h.do(http.MethodPost, "/api/files/uploads",
		jsonBody(t, map[string]any{
			"path": "", "name": "eicar-resumable.txt", "size": len(eicarText),
		}), jsonCT())
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.ID == "" {
		t.Fatalf("session id: %v %s", err, body)
	}
	resp = h.do(http.MethodPut, "/api/files/uploads/"+created.ID, strings.NewReader(eicarText),
		map[string]string{
			"Content-Range": fmt.Sprintf("bytes 0-%d/%d", len(eicarText)-1, len(eicarText)),
		})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("chunk: %d", resp.StatusCode)
	}
	resp = h.do(http.MethodPost, "/api/files/uploads/"+created.ID+"/complete", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("complete: %d", resp.StatusCode)
	}

	drain(t, w)
	sum := sha256.Sum256([]byte(eicarText))
	if err := h.meta.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		rec, rerr := tx.BlobScan(ctx, sum)
		if rerr != nil {
			return rerr
		}
		if rec.State != store.ScanInfected {
			t.Fatalf("resumable verdict = %q, want infected", rec.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestLiveClamAVBlocksAnInfectedHistoricalVersion: a version is content too. The current revision
// may be clean while the old one is infected; the version route must refuse the old bytes.
func TestLiveClamAVBlocksAnInfectedHistoricalVersion(t *testing.T) {
	h, w := liveClamd(t)
	h.uploadFile(t, "eicar-history.txt", eicarText)
	// Overwrite immediately: v1 becomes the EICAR bytes, the current revision is benign.
	h.uploadFile(t, "eicar-history.txt", strings.Repeat("benign replacement\n", 100))

	drain(t, w)

	// Current revision: clean and readable.
	resp := h.do(http.MethodGet, "/api/files/download?path=eicar-history.txt", nil, nil)
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("current revision: %d %s", resp.StatusCode, body)
	}
	// Historical revision: the real daemon detected it, so it is refused.
	resp = h.do(http.MethodGet, "/api/files/version?path=eicar-history.txt&version=1", nil, nil)
	body = readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("infected version 1 = %d (%s), want 409", resp.StatusCode, body)
	}
}
