// Package golden pins the byte output of formats this repository persists or
// publishes, so a Go toolchain upgrade cannot silently change what is written to
// disk, to PostgreSQL, or to an exported/anchored artefact.
//
// Why the fixtures are generated under the OLD toolchain and never regenerated to
// match a new one: a toolchain upgrade is supposed to be a build change, not a data
// change. encoding/json has changed formatting details between Go releases before
// (and Go 1.27 reimplements v1 encoding/json on top of encoding/json/v2 while
// promising historical behaviour). A failure here means new code would write bytes
// that older readers — and, for the audit chain, every historical hash whose
// preimage contains JSON — do not agree with. That needs a versioned format or a
// migration, not a refreshed fixture.
//
// A fixture may be deliberately regenerated only when the format itself is being
// versioned and the old bytes remain readable:
//
//	go test ./internal/... ./cmd/... -run TestGolden -args -update-golden
//
// (The flag follows -args because `go test` otherwise claims an unknown leading
// flag for itself.) Existing fixtures live in testdata/ under this package. The
// toolchain is recorded in the commit that added them, and the compatibility
// evidence is the same tests passing under both the old and new toolchain.
package golden

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// update rewrites fixtures instead of comparing. It is a test flag, so the
// normal path can never mutate a fixture and pass.
var update = flag.Bool("update-golden", false,
	"rewrite golden fixtures (only for a deliberate, versioned format change)")

// fixtureDir is resolved from this source file rather than the working
// directory, so a test in any package reads the same committed fixtures.
var fixtureDir = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("golden: cannot locate the fixture directory from runtime.Caller")
	}
	return filepath.Join(filepath.Dir(file), "testdata")
}()

// Assert requires got to be byte-identical to the committed fixture name.
//
// The failure reports the first differing byte and a window around it, because
// "the JSON changed" is not actionable when the change is one escaping decision
// in the middle of a 300-byte record.
func Assert(t *testing.T, name string, got []byte) {
	t.Helper()

	path := filepath.Join(fixtureDir, name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("golden: create fixture directory: %v", err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("golden: write %s: %v", path, err)
		}
		t.Logf("golden: updated %s (%d bytes)", name, len(got))
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden fixture %s is missing or unreadable: %v\n"+
			"A missing fixture is not regenerated here on purpose: it was created "+
			"under the previously supported toolchain, and recreating it with the new "+
			"one would make the test agree with whatever the new runtime does.", name, err)
	}

	if bytes.Equal(want, got) {
		return
	}

	at := 0
	for at < len(want) && at < len(got) && want[at] == got[at] {
		at++
	}
	t.Fatalf("golden fixture %s differs at byte %d: the runtime's encoding changed\n"+
		"want (%d bytes): %s\n"+
		"got  (%d bytes): %s",
		name, at, len(want), window(want, at), len(got), window(got, at))
}

// window renders the bytes around at, bounded so a large fixture cannot flood
// the test output.
func window(b []byte, at int) string {
	const before, after = 20, 80
	start := at - before
	if start < 0 {
		start = 0
	}
	end := start + before + after
	if end > len(b) {
		end = len(b)
	}
	return fmt.Sprintf("%q", b[start:end])
}
