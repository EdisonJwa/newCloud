package server

// Golden compatibility fixtures for the audit export endpoint.
//
// The export is the artefact an operator hands to an auditor and feeds back into
// `newcloud audit verify --export`. Its field names, ordering, escaping, timestamp
// layout and hash encoding are therefore a persisted format even though it is served
// over HTTP: a version that writes something the other command cannot read turns an
// honest export into "the record was modified".
//
// exported_at is the one field produced from the wall clock. It is normalised to a
// placeholder before comparison (and separately checked to be RFC 3339), so the rest
// of the document is pinned byte for byte. The CSV export has no clock-dependent
// field at all and is pinned verbatim.

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/EdisonJwa/newCloud/internal/audit"
	"github.com/EdisonJwa/newCloud/internal/auditverify"
	"github.com/EdisonJwa/newCloud/internal/golden"
	"github.com/EdisonJwa/newCloud/internal/store"
)

// goldenAuditRows builds a two-event chain and the version map the export endpoint
// receives from AuditVersionReader.
func goldenAuditRows(t *testing.T) ([]store.AuditRow, map[int64]int) {
	t.Helper()
	actor := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	share := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	size := int64(12345)

	first := audit.Event{
		ID:          1,
		Time:        time.Date(2026, 10, 24, 12, 34, 56, 789123456, time.UTC),
		ActorKind:   audit.ActorUser,
		ActorUserID: &actor,
		ActorEmail:  "alice@example.test",
		ActorIP:     "203.0.113.9",
		UserAgent:   "Mozilla/5.0 (compatible; golden <test>)",
		Action:      audit.ActionFileRead,
		TargetKind:  audit.TargetNode,
		TargetID:    "33333333-3333-3333-3333-333333333333",
		ShareID:     &share,
		Result:      audit.ResultOK,
		Bytes:       &size,
		Metadata:    map[string]any{"name": "report <2026> & draft.pdf", "seq": 1},
		PrevHash:    audit.GenesisHash,
		HashVersion: 1,
	}
	if err := first.Seal(); err != nil {
		t.Fatalf("seal first event: %v", err)
	}

	// The second event is version 2 and has empty optional columns, so the export's
	// omitempty decisions are pinned as well.
	second := audit.Event{
		ID:          2,
		Time:        time.Date(2026, 10, 24, 12, 35, 0, 0, time.UTC),
		ActorKind:   audit.ActorAnonymous,
		ActorIP:     "2001:db8::7",
		Action:      audit.ActionShareDownload,
		TargetKind:  audit.TargetShare,
		TargetID:    share.String(),
		Result:      audit.ResultDenied,
		Metadata:    map[string]any{"reason": "expired"},
		PrevHash:    first.Hash,
		RequestID:   "req-01JABCDEF0123456789",
		AuthMethod:  "share_link",
		HashVersion: 2,
	}
	if err := second.Seal(); err != nil {
		t.Fatalf("seal second event: %v", err)
	}

	return []store.AuditRow{
		{
			ID: first.ID, Time: first.Time, ActorKind: string(first.ActorKind),
			ActorUserID: first.ActorUserID, ActorEmail: first.ActorEmail,
			ActorIP: first.ActorIP, UserAgent: first.UserAgent,
			Action: string(first.Action), TargetKind: string(first.TargetKind),
			TargetID: first.TargetID, ShareID: first.ShareID, Result: string(first.Result),
			Bytes: first.Bytes, Metadata: first.Metadata,
			PrevHash: first.PrevHash, Hash: first.Hash,
		},
		{
			ID: second.ID, Time: second.Time, ActorKind: string(second.ActorKind),
			ActorIP: second.ActorIP, Action: string(second.Action),
			TargetKind: string(second.TargetKind), TargetID: second.TargetID,
			Result: string(second.Result), Metadata: second.Metadata,
			PrevHash: second.PrevHash, Hash: second.Hash,
			RequestID: second.RequestID, AuthMethod: second.AuthMethod,
		},
	}, map[int64]int{1: 1, 2: 2}
}

var exportedAtValue = regexp.MustCompile(`"exported_at":"([^"]*)"`)

// TestGoldenAuditExportJSON pins the server's JSON export after normalising the one
// clock-dependent value.
func TestGoldenAuditExportJSON(t *testing.T) {
	rows, versions := goldenAuditRows(t)
	rec := httptest.NewRecorder()
	writeAuditJSON(rec, rows, len(rows), versions)

	body := rec.Body.Bytes()
	m := exportedAtValue.FindSubmatch(body)
	if m == nil {
		t.Fatalf("export has no exported_at field:\n%s", body)
	}
	if _, err := time.Parse(time.RFC3339, string(m[1])); err != nil {
		t.Fatalf("exported_at %q is not RFC 3339: %v", m[1], err)
	}
	normalised := exportedAtValue.ReplaceAll(body, []byte(`"exported_at":"<normalised>"`))
	golden.Assert(t, "server-audit-export.json", normalised)

	// The committed shape must still be readable by the command that verifies it.
	path := filepath.Join(t.TempDir(), "audit-export.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write export: %v", err)
	}
	events, err := auditverify.LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile on the exported JSON: %v", err)
	}
	if report := auditverify.VerifyEvents(events); !report.OK() {
		t.Fatalf("the JSON export does not verify under this runtime: %v", report.Err)
	}
}

// TestGoldenAuditExportCSV pins the CSV export and its readability by the verifier.
func TestGoldenAuditExportCSV(t *testing.T) {
	rows, versions := goldenAuditRows(t)
	rec := httptest.NewRecorder()
	writeAuditCSV(rec, rows, versions)

	body := rec.Body.Bytes()
	golden.Assert(t, "server-audit-export.csv", body)

	path := filepath.Join(t.TempDir(), "audit-export.csv")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write export: %v", err)
	}
	events, err := auditverify.LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile on the exported CSV: %v", err)
	}
	if report := auditverify.VerifyEvents(events); !report.OK() {
		t.Fatalf("the CSV export does not verify under this runtime: %v", report.Err)
	}
}

// TestGoldenAuditExportTruncationSignal is a semantic guard: an export that returns
// fewer rows than matched must say so in the body, because the JSON document is what
// survives once the HTTP headers are gone.
func TestGoldenAuditExportTruncationSignal(t *testing.T) {
	rows, versions := goldenAuditRows(t)
	rec := httptest.NewRecorder()
	writeAuditJSON(rec, rows, len(rows)+1, versions) // total > returned => truncated

	body := rec.Body.Bytes()
	if !bytes.Contains(body, []byte(`"truncated":true`)) {
		t.Fatal("a truncated export did not say so in its body")
	}
	if !bytes.Contains(body, []byte(`"total_matched":3`)) {
		t.Fatalf("a truncated export did not report the matched count:\n%s", body)
	}
}
