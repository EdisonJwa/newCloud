package av

// Live clamd integration (CS-02).
//
// The protocol tests in clamd_test.go speak INSTREAM against a listener written in this package,
// which proves the framing but not that clamd accepts it. These run only against a real daemon and
// are part of the mandatory integration gate: with REQUIRE_INTEGRATION set, a missing daemon is a
// failure, not a skip.
//
// They use EICAR, the standard harmless antivirus test string, and never real malware.

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const eicar = "X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"

// liveClamdAddr returns the daemon address, or skips/fails per REQUIRE_INTEGRATION.
func liveClamdAddr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("TEST_CLAMD_ADDR")
	if addr == "" {
		if os.Getenv("REQUIRE_INTEGRATION") != "" {
			t.Fatal("REQUIRE_INTEGRATION is set but TEST_CLAMD_ADDR is empty: the mandatory " +
				"ClamAV gate would skip. Fix the daemon rather than this assertion.")
		}
		t.Skip("TEST_CLAMD_ADDR not set; skipping live clamd tests")
	}
	return addr
}

// TestLiveClamdPassesCleanContent: a stream with no signature comes back Clean.
func TestLiveClamdPassesCleanContent(t *testing.T) {
	c := NewClamd(liveClamdAddr(t), 30*time.Second)
	body := strings.Repeat("this text contains nothing the scanner knows\n", 1000)

	verdict, sig, err := c.Scan(context.Background(), strings.NewReader(body))
	if err != nil {
		t.Fatalf("a clean stream failed to scan: %v", err)
	}
	if verdict != Clean || sig != "" {
		t.Fatalf("verdict=%q sig=%q, want clean", verdict, sig)
	}
}

// TestLiveClamdDetectsEICAR is the end-to-end proof that the INSTREAM framing, the daemon and the
// reply parser agree on a real detection.
func TestLiveClamdDetectsEICAR(t *testing.T) {
	c := NewClamd(liveClamdAddr(t), 30*time.Second)

	verdict, sig, err := c.Scan(context.Background(), strings.NewReader(eicar))
	if err != nil {
		t.Fatalf("EICAR scan failed: %v", err)
	}
	if verdict != Infected {
		t.Fatalf("EICAR verdict = %q, want infected", verdict)
	}
	if sig == "" {
		t.Fatal("the daemon named no signature for EICAR")
	}
	t.Logf("real clamd signature: %s", sig)
}

// TestLiveClamdScansALargeBinaryStream: the INSTREAM path must work for a stream much larger
// than one 32 KiB chunk, including bytes that are not text. The assertion is the verdict for a
// stream with no signature, because the detection case is covered by TestLiveClamdDetectsEICAR.
//
// An earlier version of this test combined the two: EICAR plus padding, expecting a detection.
// The real daemon answered "clean" across two CI runs — with the padding before the sample and
// then after it — so the built-in Eicartest signature is narrower than "contains these bytes"
// (its match is conditioned on the file it sees, not just on a substring). That was a wrong
// assertion about the scanner, not a defect in this client. The two properties are now separate:
// large/binary framing here, detection in TestLiveClamdDetectsEICAR with the exact sample.
func TestLiveClamdScansALargeBinaryStream(t *testing.T) {
	c := NewClamd(liveClamdAddr(t), 30*time.Second)
	stream := strings.Repeat("\x00\x01\x02\xfe\xffbinary padding", 4000) // ~72 KiB

	verdict, sig, err := c.Scan(context.Background(), strings.NewReader(stream))
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if verdict != Clean || sig != "" {
		t.Fatalf("verdict=%q sig=%q, want clean", verdict, sig)
	}
}

// TestLiveClamdClassifiesTheDaemonsSizeLimit: the CI daemon is configured with a small
// StreamMaxLength, and content above it must be ErrStreamTooLarge rather than "clean" or a retryable
// outage. TEST_CLAMD_STREAM_MAX_BYTES states the configured limit.
func TestLiveClamdClassifiesTheDaemonsSizeLimit(t *testing.T) {
	addr := liveClamdAddr(t)
	raw := os.Getenv("TEST_CLAMD_STREAM_MAX_BYTES")
	if raw == "" {
		if os.Getenv("REQUIRE_INTEGRATION") != "" {
			t.Fatal("REQUIRE_INTEGRATION is set but TEST_CLAMD_STREAM_MAX_BYTES is empty: the " +
				"size-limit case would skip silently")
		}
		t.Skip("TEST_CLAMD_STREAM_MAX_BYTES not set; skipping the size-limit case")
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 {
		t.Fatalf("TEST_CLAMD_STREAM_MAX_BYTES = %q, want a positive integer", raw)
	}

	c := NewClamd(addr, 60*time.Second)
	// Comfortably over the limit, and over one 32 KiB chunk so the refusal arrives mid-stream.
	body := strings.Repeat("a", int(limit)+2*chunkSize)
	_, _, serr := c.Scan(context.Background(), strings.NewReader(body))
	if !errors.Is(serr, ErrStreamTooLarge) {
		t.Fatalf("content above StreamMaxLength returned %v, want ErrStreamTooLarge; a retryable "+
			"error here means the job backs off forever on bytes the daemon will never accept", serr)
	}
}
