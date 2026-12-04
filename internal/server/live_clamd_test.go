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
	"io"
	"log/slog"
	"net/http"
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

	// After the real daemon named the signature, the content is quarantined everywhere.
	resp = h.do(http.MethodGet, "/api/files/download?path=eicar-rest.txt", nil, nil)
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("download after detection = %d (%s), want 409", resp.StatusCode, body)
	}
	if strings.Contains(body, "EICAR") || strings.Contains(body, "Eicar") {
		t.Fatalf("the refusal names the signature: %s", body)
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

	req, err := http.NewRequest("PUT", h.srv.URL+"/dav/alice/eicar-dav.txt", strings.NewReader(eicarText))
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-wc_session", Value: h.session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("WebDAV PUT: %d", resp.StatusCode)
	}

	drain(t, w)

	req, err = http.NewRequest(http.MethodGet, h.srv.URL+"/dav/alice/eicar-dav.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-wc_session", Value: h.session})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("WebDAV GET after detection = %d, want 409", resp.StatusCode)
	}
}

// eicarText is the standard harmless antivirus test string.
const eicarText = "X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
