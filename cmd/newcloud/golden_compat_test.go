package main

// Golden compatibility fixture for the portable export manifest (§9.5).
//
// manifest.json is written by one binary and read by a person or a tool with no
// knowledge of this schema, possibly after an upgrade has changed the writer. It is
// also the export's completion marker: the file only exists once every content file
// verified. Its field order, timestamp layout, optional ETag and number formatting
// are therefore part of the output contract, not an implementation detail.
//
// The fixture was generated under Go 1.26.11.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

func goldenExportManifest() exportManifest {
	return exportManifest{
		GeneratedAt: time.Date(2026, 12, 1, 9, 30, 0, 123456789, time.UTC),
		Account: exportAccount{
			ID:       "11111111-1111-1111-1111-111111111111",
			Username: "alice",
			Email:    "alice@example.test",
		},
		Root: "alice",
		Files: []exportFile{
			{
				Path: "Photos/2026/quarterly report <final> & signed.pdf",
				Size: 1048576, Mime: "application/pdf",
				ETag:     "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
				SHA256:   "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
				Modified: time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC),
				Created:  time.Date(2026, 1, 2, 3, 4, 5, 600000000, time.UTC),
			},
			{
				// Empty ETag: omitempty must keep the key out, because an empty string
				// would claim the file had an ETag of "".
				Path: "notes.txt", Size: 5, Mime: "text/plain; charset=utf-8",
				SHA256:   "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824",
				Modified: time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC),
				Created:  time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
			},
		},
		Directories: []string{"Photos", "Photos/2026"},
		Skipped: []exportSkip{{
			Path:   "orphan.bin",
			Reason: "the node has no path from the account root; it is unreachable in the tree",
		}},
		Totals: exportTotals{Files: 2, Directories: 2, Bytes: 1048581, Skipped: 1},
	}
}

// TestGoldenExportManifest pins the bytes runExport writes to manifest.json.
func TestGoldenExportManifest(t *testing.T) {
	man := goldenExportManifest()
	body, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	// runExport appends a newline, so the fixture is the exact file content.
	golden.Assert(t, "cmd-export-manifest.json", append(body, '\n'))

	// The committed file must still decode into the same manifest: a reader from an
	// older or newer version has only these bytes.
	var back exportManifest
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("unmarshal the pinned manifest: %v", err)
	}
	if back.Root != "alice" || len(back.Files) != 2 || back.Totals.Bytes != 1048581 {
		t.Fatalf("pinned manifest decoded differently: %+v", back)
	}
	if back.Files[1].ETag != "" {
		t.Fatalf("the empty ETag was not omitted: %q", back.Files[1].ETag)
	}
}
