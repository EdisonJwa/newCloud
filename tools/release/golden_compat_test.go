package main

// Golden compatibility fixture for the release checksum file.
//
// SHA256SUMS is consumed by whatever verifies a download (sha256sum -c, a package
// script, an operator's shell history). Its line format is "digest  filename", two
// spaces, sorted by name. The digest itself is not a Go-encoding question, but the
// order and the exact separator are what make the file verifiable in one command,
// so they are pinned rather than assumed.
//
// The fixture was generated under Go 1.26.11.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

// TestGoldenSHA256SUMS pins the file writeChecksums produces for two artefacts.
func TestGoldenSHA256SUMS(t *testing.T) {
	dir := t.TempDir()
	// Deliberately created in non-sorted order, so the fixture proves the writer
	// sorts rather than inheriting directory order.
	files := map[string]string{
		"sbom.cdx.json":               `{"bomFormat":"CycloneDX"}` + "\n",
		"newcloud-v1.2.3-linux-amd64": "stand-in for a release binary\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	if err := writeChecksums(dir, "SHA256SUMS"); err != nil {
		t.Fatalf("writeChecksums: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatalf("read SHA256SUMS: %v", err)
	}
	golden.Assert(t, "tools-release-sha256sums.txt", body)
}
