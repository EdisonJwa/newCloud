package server_test

// Resuming a tus upload across a server restart, against the real handlers.
//
// The browser's resume logic is tested in the client's own suite. What this covers is the half a
// client test cannot: that the offset a client holds after a restart is one the SERVER still
// acknowledges, through the real creation, HEAD and PATCH handlers and the real session manager's
// recovery. A client that stores its URL and offset is only useful if the bytes behind them survived
// the process that received them.
//
// The restart is simulated the way production does it: `Shutdown` (not `Close`) stops the manager
// without discarding anything, a NEW manager is built over the same staging directory, and a NEW
// server is started with it. `Shutdown` is the function main calls on SIGTERM; using `Close` here
// would test the destructive path and prove the opposite of what resume promises.

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/config"
	"github.com/EdisonJwa/newCloud/internal/server"
	"github.com/EdisonJwa/newCloud/internal/upload"
)

// stagingDirOf returns the directory the harness manager stages in, so a second manager can adopt it.
func stagingDirOf(t *testing.T, h *harness) string {
	t.Helper()
	// The manager exposes Dir() for exactly this: a caller that has to compute a staging path after
	// the process that created it is gone.
	return h.uploads.Dir()
}

// tusMetadataPair encodes one metadata entry the way a client does.
func tusMetadataPair(key, value string) string {
	return key + " " + base64.StdEncoding.EncodeToString([]byte(value))
}

// TestTusResumeSurvivesAServerRestart is the acceptance test for "resume after server restart".
func TestTusResumeSurvivesAServerRestart(t *testing.T) {
	h := newHarness(t)

	// The whole file, split in two. The first half is acknowledged before the restart; the second is
	// sent to the NEW server.
	content := strings.Repeat("newCloud tus resume ", 8)
	half := len(content) / 2
	// A chunk boundary that does not fall on a UTF-8 rune does not matter here: the bytes are opaque.
	first := content[:half]
	second := content[half:]

	create := h.do(http.MethodPost, "/api/files/tus", nil, map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Length": fmt.Sprint(len(content)),
		"Upload-Metadata": strings.Join([]string{
			tusMetadataPair("filename", "restarted.txt"),
			tusMetadataPair("destination", ""),
		}, ","),
	})
	createBody := readBody(create)
	create.Body.Close()
	if create.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", create.StatusCode, createBody)
	}
	location := create.Header.Get("Location")
	if location == "" {
		t.Fatal("creation returned no Location")
	}
	wantExpires := create.Header.Get("Upload-Expires")
	if wantExpires == "" {
		t.Fatal("creation returned no Upload-Expires; the expiration extension is what lets a client " +
			"decide between resuming and restarting")
	}
	if _, err := time.Parse(http.TimeFormat, wantExpires); err != nil {
		t.Fatalf("Upload-Expires %q is not an HTTP date: %v", wantExpires, err)
	}

	firstPatch := h.do(http.MethodPatch, location, strings.NewReader(first), map[string]string{
		"Tus-Resumable":   "1.0.0",
		"Upload-Offset":   "0",
		"Content-Type":    "application/offset+octet-stream",
		"Upload-Checksum": "sha256 " + base64.StdEncoding.EncodeToString(sha256Sum(first)),
	})
	firstBody := readBody(firstPatch)
	firstPatch.Body.Close()
	if firstPatch.StatusCode != http.StatusNoContent {
		t.Fatalf("first chunk: %d %s", firstPatch.StatusCode, firstBody)
	}
	if got := firstPatch.Header.Get("Upload-Offset"); got != fmt.Sprint(len(first)) {
		t.Fatalf("Upload-Offset after the first chunk = %q, want %d", got, len(first))
	}

	// ---- the restart ----
	//
	// The old server is stopped through the same call main makes on SIGTERM, and a NEW manager is
	// built over the SAME staging directory. A manager built over a different directory would pass
	// this test while the real deployment lost every upload on a deploy.
	staging := stagingDirOf(t, h)
	if err := h.uploads.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	restarted, err := upload.NewManager(staging, time.Hour, 4)
	if err != nil {
		t.Fatalf("recovery: %v", err)
	}
	t.Cleanup(restarted.Close)
	if restarted.Recovered() != 1 {
		t.Fatalf("recovered %d sessions after the restart, want 1: the staging record did not come back",
			restarted.Recovered())
	}

	newServer := restartedServer(t, h, restarted)

	// HEAD through the NEW server: the session the client holds a URL for must still be there, at the
	// offset it acknowledged.
	req, err := http.NewRequest(http.MethodHead, newServer.URL+location, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-wc_session", Value: h.session})
	req.Header.Set("Tus-Resumable", "1.0.0")
	head, err := newServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	head.Body.Close()
	if head.StatusCode != http.StatusOK {
		t.Fatalf("HEAD after the restart answered %d: the client's stored URL is dead and its resume "+
			"would silently restart a multi-gigabyte upload", head.StatusCode)
	}
	if got := head.Header.Get("Upload-Offset"); got != fmt.Sprint(len(first)) {
		t.Fatalf("Upload-Offset after the restart = %q, want %q", got, fmt.Sprint(len(first)))
	}
	if got := head.Header.Get("Upload-Expires"); got == "" {
		t.Fatal("HEAD after the restart carries no Upload-Expires")
	}

	// The second half goes to the new process at the offset the old one acknowledged.
	secondPatch := doOn(t, newServer, h.session, http.MethodPatch, location, strings.NewReader(second), map[string]string{
		"Tus-Resumable":   "1.0.0",
		"Upload-Offset":   fmt.Sprint(len(first)),
		"Content-Type":    "application/offset+octet-stream",
		"Upload-Checksum": "sha256 " + base64.StdEncoding.EncodeToString(sha256Sum(second)),
	})
	secondBody := readBody(secondPatch)
	secondPatch.Body.Close()
	if secondPatch.StatusCode != http.StatusNoContent {
		t.Fatalf("second chunk after the restart: %d %s", secondPatch.StatusCode, secondBody)
	}

	// The published file is the whole content, byte for byte: a recovery that lost the first half
	// would still answer 204 here if the offset had been reset, so this assertion is the one that
	// proves the bytes survived rather than the session record alone.
	get := doOn(t, newServer, h.session, http.MethodGet, "/api/files/download?path=restarted.txt", nil, nil)
	body := readBody(get)
	get.Body.Close()
	if body != content {
		t.Fatalf("the resumed upload holds %d bytes, want %d", len(body), len(content))
	}
}

// TestTusStaleOffsetAfterRestartReportsTheRecoveredOffset is the other half of resume: a client that
// wakes up with an offset the server does not agree with must be told the server's own.
func TestTusStaleOffsetAfterRestartReportsTheRecoveredOffset(t *testing.T) {
	h := newHarness(t)
	content := "0123456789abcdef"
	location := h.tusCreate(t, "stale-after-restart.txt", len(content))

	acknowledged := content[:6]
	patch := h.do(http.MethodPatch, location, strings.NewReader(acknowledged), map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Offset": "0",
		"Content-Type":  "application/offset+octet-stream",
	})
	patch.Body.Close()
	if patch.StatusCode != http.StatusNoContent {
		t.Fatalf("first chunk: %d", patch.StatusCode)
	}

	staging := stagingDirOf(t, h)
	if err := h.uploads.Shutdown(); err != nil {
		t.Fatal(err)
	}
	restarted, err := upload.NewManager(staging, time.Hour, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	newServer := restartedServer(t, h, restarted)

	// The client thinks fewer bytes landed than the server acknowledges.
	stale := doOn(t, newServer, h.session, http.MethodPatch, location, strings.NewReader(content[3:]), map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Offset": "3",
		"Content-Type":  "application/offset+octet-stream",
	})
	staleBody := readBody(stale)
	stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("a stale offset after a restart answered %d (%s), want 409", stale.StatusCode, staleBody)
	}
	if got := stale.Header.Get("Upload-Offset"); got != "6" {
		t.Fatalf("the 409 after a restart reports Upload-Offset %q, want the recovered 6: a client that is "+
			"not told the recovered offset cannot resume", got)
	}
}

// restartedServer builds a second server over an existing metadata store and a recovered manager.
//
// It reuses the harness's store, authorizer and session, because the point is the upload manager's
// recovery, not a second deployment: the account and its tree are supposed to be the same ones.
func restartedServer(t *testing.T, h *harness, uploads *upload.Manager) *httptest.Server {
	t.Helper()
	cfg := *h.cfg
	deps := server.Deps{
		Config:  cfg,
		Meta:    h.meta,
		Content: h.content,
		Blobs:   h.blobs,
		Authz:   h.authz,
		// The session tokens were minted by the harness's issuer; reusing the same store keeps them
		// valid, which is what a real restart with a persisted session table does.
		Sessions: h.sessions,
		Uploads:  uploads,
		Log:      testLogger(t),
		Version:  "test",
	}
	uploads.SetMaxPendingBytes(cfg.Limits.MaxPendingUploadBytes)
	s, err := server.New(deps)
	if err != nil {
		t.Fatalf("build the restarted server: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// doOn issues an authenticated request against a specific server, which the restart tests need
// because the harness's own client still points at the stopped one.
func doOn(t *testing.T, srv *httptest.Server, session, method, path string, body io.Reader,
	headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-wc_session", Value: session})
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// sha256Sum is the digest of a chunk, for the checksum header.
func sha256Sum(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	return sum[:]
}

// TestTusCreationRefusesOverMaxFileBytes pins the 413 the browser maps to `file_too_large`.
//
// The harness sets limits.max_file_bytes to 1 MiB, so a declared length one byte over is refused at
// creation — before a session exists and before a byte is accepted. The client branches on the
// message to tell this apart from a refused CHUNK, so the server's wording is part of the contract.
func TestTusCreationRefusesOverMaxFileBytes(t *testing.T) {
	h := newHarness(t)
	limit := h.cfg.Limits.MaxFileBytes

	resp := h.do(http.MethodPost, "/api/files/tus", nil, map[string]string{
		"Tus-Resumable":   "1.0.0",
		"Upload-Length":   fmt.Sprint(limit + 1),
		"Upload-Metadata": tusMetadataPair("filename", "too-big.bin"),
	})
	body := readBody(resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("a declared length of %d against a %d-byte limit answered %d (%s), want 413",
			limit+1, limit, resp.StatusCode, body)
	}
	if strings.Contains(strings.ToLower(body), "upload_chunk_bytes") {
		t.Fatalf("the FILE refusal mentions the chunk limit (%q); the client would retry the upload with "+
			"smaller chunks instead of reporting that the file can never be sent", body)
	}
	if h.uploads.Count() != 0 {
		t.Fatalf("a refused creation left %d sessions behind", h.uploads.Count())
	}
}

// TestTusChunkOverTheLimitIsRefusedWith413 pins the other half: a chunk over
// limits.upload_chunk_bytes is 413 and names the setting, which is what lets the client shrink the
// chunk instead of failing the upload.
func TestTusChunkOverTheLimitIsRefusedWith413(t *testing.T) {
	h := newHarnessWith(t, func(c *config.Config) {
		c.Limits.UploadChunkBytes = 64
	})
	location := h.tusCreate(t, "chunked.bin", 200)

	patch := h.do(http.MethodPatch, location, strings.NewReader(strings.Repeat("x", 128)), map[string]string{
		"Tus-Resumable": "1.0.0",
		"Upload-Offset": "0",
		"Content-Type":  "application/offset+octet-stream",
	})
	body := readBody(patch)
	patch.Body.Close()
	if patch.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("a 128-byte chunk against a 64-byte limit answered %d (%s), want 413",
			patch.StatusCode, body)
	}
	if !strings.Contains(body, "upload_chunk_bytes") {
		t.Fatalf("the refusal does not name limits.upload_chunk_bytes (%q); the client cannot tell it "+
			"apart from a file-size refusal", body)
	}
	if got := patch.Header.Get("Upload-Offset"); got != "" && got != "0" {
		t.Fatalf("the refused chunk moved the offset to %q", got)
	}
}
