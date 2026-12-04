package main

// Golden compatibility fixture for the release SBOM.
//
// The CycloneDX document is a published artefact consumed by dependency scanners and
// archived alongside the binaries; `release.yml` greps it and a scanner parses it.
// Its struct field order, indentation, optional fields and trailing newline are what
// downstream tools see, so they are pinned against the runtime that encodes it.
//
// Timestamps and module versions legitimately vary per build; the fixture describes
// the ENCODING of a fixed document, not any one release's inventory.
//
// The fixture was generated under Go 1.26.11.

import (
	"encoding/json"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

func goldenBOM() bom {
	return bom{
		BOMFormat:   "CycloneDX",
		SpecVersion: "1.5",
		Version:     1,
		Metadata: bomMetadata{
			Timestamp: "2026-12-01T09:30:00Z",
			Tools:     []tool{{Vendor: "newcloud", Name: "sbom", Version: "1"}},
			Component: &component{
				Type: "application", Name: "newcloud", Version: "v1.2.3",
				PURL: "pkg:golang/newcloud@v1.2.3",
			},
		},
		Components: []component{
			{
				Type: "library", Name: "github.com/jackc/pgx/v5", Version: "v5.11.0",
				PURL: "pkg:golang/github.com/jackc/pgx/v5@v5.11.0", Scope: "optional",
			},
			{
				// A replacement carries the property the scanner matches on.
				Type: "library", Name: "example.com/replacement", Version: "v1.0.0",
				PURL: "pkg:golang/example.com/replacement@v1.0.0",
				Properties: []prop{{
					Name:  "newcloud:replaces",
					Value: "example.com/original@v0.9.0",
				}},
			},
		},
	}
}

// TestGoldenSBOM pins the bytes tools/sbom writes to sbom.cdx.json.
func TestGoldenSBOM(t *testing.T) {
	doc := goldenBOM()
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal SBOM: %v", err)
	}
	body = append(body, '\n')
	golden.Assert(t, "tools-sbom.json", body)

	var back bom
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("the pinned SBOM is not readable: %v", err)
	}
	if back.BOMFormat != "CycloneDX" || len(back.Components) != 2 {
		t.Fatalf("pinned SBOM decoded differently: %+v", back)
	}
	if back.Components[1].Properties[0].Value != "example.com/original@v0.9.0" {
		t.Fatalf("replacement property did not round-trip: %+v", back.Components[1])
	}
}
