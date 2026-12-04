package audit

// Golden compatibility fixtures for the two byte formats this package owns:
//
//   - the hash preimage (and therefore every stored audit hash), and
//   - the JSON line written into a prune archive.
//
// Both are written by one toolchain and later read by another: a chain published by
// a released binary must keep verifying after an upgrade, and an archive written
// before an upgrade must keep loading. encoding/json output is part of the hash
// input, so a change in key ordering, HTML escaping, number formatting or time
// formatting is a silent chain break. These fixtures make that a test failure.
//
// The fixtures were generated under Go 1.26.11 (the toolchain this repository
// supported before the 1.27 floor), not regenerated under the new one.

import (
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

// goldenMetadata is deliberately hostile to a generic encoder: HTML-sensitive
// characters, unicode, a line separator, mixed number types, nested objects and a
// null. Each of those has a different escaping/formatting rule in encoding/json.
func goldenMetadata() map[string]any {
	return map[string]any{
		"alphabet":  []any{"b", "a"},
		"big":       int64(9007199254740993),
		"bytes":     int64(12345),
		"count":     int(7),
		"enabled":   true,
		"filename":  "report <2026> & draft.pdf",
		"nested":    map[string]any{"z": 1, "a": "x"},
		"nil":       nil,
		"ratio":     0.25,
		"separator": "a\u2028b",
		"tiny":      0.0000001,
		"unicode":   "café ✓",
		"zero":      0,
	}
}

func goldenEvent(hashVersion int) Event {
	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	shareID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	n := int64(12345)

	e := Event{
		ID: 42,
		// Nanoseconds are dropped by the canonical preimage (second precision) and kept
		// by the JSON archive. Both formats are pinned, so the difference is visible.
		Time:        time.Date(2026, 10, 24, 12, 34, 56, 789123456, time.UTC),
		ActorKind:   ActorUser,
		ActorUserID: &userID,
		ActorEmail:  "alice@example.test",
		// An expanded IPv6 spelling: the preimage normalises it, the archive preserves
		// the stored column value.
		ActorIP:     "2001:0db8:0000:0000:0000:0000:0000:0007",
		UserAgent:   "Mozilla/5.0 (compatible; golden <test> & bytes)",
		Action:      ActionFileWrite,
		TargetKind:  TargetNode,
		TargetID:    "33333333-3333-3333-3333-333333333333",
		ShareID:     &shareID,
		Result:      ResultOK,
		Bytes:       &n,
		Metadata:    goldenMetadata(),
		PrevHash:    []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f},
		RequestID:   "req-01JABCDEF0123456789",
		AuthMethod:  "session",
		HashVersion: hashVersion,
	}
	if err := e.Seal(); err != nil {
		panic("audit: seal golden event: " + err.Error())
	}
	return e
}

// TestGoldenAuditMetadataJSON pins canonicalJSON: sorted keys, no whitespace, Go's
// HTML escaping and number formatting. This byte string is embedded in the preimage.
func TestGoldenAuditMetadataJSON(t *testing.T) {
	body, err := canonicalJSON(goldenMetadata())
	if err != nil {
		t.Fatalf("canonicalJSON: %v", err)
	}
	golden.Assert(t, "audit-metadata.json", body)
}

// TestGoldenAuditPreimages pins the version-1 and version-2 hash preimages.
//
// The preimage is the exact byte string SHA-256 covers. Nothing about it is
// self-describing: a reader has no way to notice that a field moved or that a
// number was spelled differently, it only sees a hash mismatch on data nobody
// edited. That is why this fixture is compared byte for byte rather than through
// a semantic decode.
func TestGoldenAuditPreimages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		file    string
	}{
		{"version 1", 1, "audit-preimage-v1.hex"},
		{"version 2", 2, "audit-preimage-v2.hex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := goldenEvent(tc.version)
			body, err := e.canonical()
			if err != nil {
				t.Fatalf("canonical: %v", err)
			}
			golden.Assert(t, tc.file, []byte(hex.EncodeToString(body)))
		})
	}
}

// TestGoldenAuditHashes pins the published digests, which are what anchors and
// exports carry. The preimage fixture explains a failure here; this fixture is the
// value an operator or auditor actually holds.
func TestGoldenAuditHashes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		file    string
	}{
		{"version 1", 1, "audit-hash-v1.hex"},
		{"version 2", 2, "audit-hash-v2.hex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := goldenEvent(tc.version)
			golden.Assert(t, tc.file, []byte(hex.EncodeToString(e.Hash)))
		})
	}
}

// TestGoldenAuditArchiveLine pins the JSONL record written by `newcloud audit
// prune`. It is one json.Encoder line over audit.Event: Go field names, RFC 3339
// nanoseconds, base64 hashes and a JSON-encoded metadata object. An archive written
// before an upgrade must stay readable after it.
func TestGoldenAuditArchiveLine(t *testing.T) {
	e := goldenEvent(2)
	line, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	// archiveAudit encodes with json.Encoder, which terminates the record with '\n'.
	golden.Assert(t, "audit-archive-event.jsonl", append(line, '\n'))

	// The fixture must also be readable back as the event it claims to be.
	var back Event
	if err := json.Unmarshal(line, &back); err != nil {
		t.Fatalf("unmarshal archive line: %v", err)
	}
	if back.HashVersion != 2 || back.RequestID != e.RequestID || back.AuthMethod != e.AuthMethod {
		t.Fatalf("archive line did not round-trip the versioned fields: %+v", back)
	}
}
