package main

// The Team Spaces adoption manifest command (ADR-0019), tested at the CLI boundary.
//
// The store-level tests already prove the analysis and the read-only guarantee. What this covers is
// the part an operator actually meets: the subcommand dispatch, the JSON document, and the fact
// that a run with no database LABELS ITSELF as fixture data instead of reporting "0 candidates" as
// though it had looked at a deployment and found nothing.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/store"
)

// TestSpacesManifestCommandWritesASelfLabellingReport runs the command without a database.
//
// DATABASE_URL is explicitly cleared: a developer machine that happens to have it set would
// otherwise point this test at a real database, which is the opposite of what it is checking.
func TestSpacesManifestCommandWritesASelfLabellingReport(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	out := filepath.Join(t.TempDir(), "manifest.json")
	if err := spacesManifestCommand([]string{"--out", out}); err != nil {
		t.Fatalf("spaces manifest: %v", err)
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read the report: %v", err)
	}
	var report store.SpacesManifestReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("the report is not valid JSON: %v\n%s", err, raw)
	}

	// The three fields that stop this output being mistaken for deployment evidence.
	if report.Source != "memory" {
		t.Fatalf("source = %q; without a database the report must name the in-memory backend",
			report.Source)
	}
	if !report.FixtureData {
		t.Fatal("a report from the in-memory backend must be labelled fixture data")
	}
	if !report.ReadOnly {
		t.Fatal("the report must state that the command is read-only")
	}
	if report.Snapshot == "" {
		t.Fatal("the report must name the isolation it read under")
	}

	// The note a human reads must say the same thing in words, because the JSON fields are what a
	// consumer checks and the note is what an operator reads.
	joined := strings.Join(report.Notes, " ")
	if !strings.Contains(joined, "fixture") {
		t.Fatalf("the notes do not warn that this is fixture data: %v", report.Notes)
	}
	if !strings.Contains(joined, "owner_group_id") {
		t.Fatalf("the notes do not say which marker was inventoried: %v", report.Notes)
	}
}

// TestSpacesManifestCommandRefusesAnUnknownSubcommand keeps a typo from looking like a clean run.
func TestSpacesManifestCommandRefusesAnUnknownSubcommand(t *testing.T) {
	if err := spacesCommand([]string{"inventory"}); err == nil {
		t.Fatal("an unknown subcommand must be refused rather than ignored")
	}
	if err := spacesCommand(nil); err == nil {
		t.Fatal("a missing subcommand must be refused")
	}
}
