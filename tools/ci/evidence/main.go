// Command evidence verifies that the mandatory integration tests actually RAN.
//
// A service container that starts is not proof that a test used it, and `go test` reports a skipped
// test as a pass at the package level. Grepping `--- SKIP:` misses indented subtest lines and any
// test that was never selected. This reads `go test -json` and requires, for every mandatory name,
// an explicit "pass" event — then refuses if any mandatory test or subtest skipped.
//
// Optional suites may skip (S3 with no credentials, a platform-only test). Mandatory ones may not:
// the whole point of the gate is that "no database in this environment" cannot look like success.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// required points each mandatory test at the package that must produce it. The package matters:
// without it, a same-named stub in another selected package would satisfy the name, and a test
// that exists in two packages could pass in the wrong one.
type requiredTest struct {
	name string
	pkg  string // suffix of the go test -json Package field
}

var required = []requiredTest{
	{"TestPGConformance", "/internal/store"},
	{"TestPGConformance/ContentScans", "/internal/store"},
	{"TestPGConformance/Namespaces", "/internal/store"},
	{"TestPGConformance/ContentScans/ResetReturnsCleanToPendingAndRefusesInfected", "/internal/store"},
	{"TestPGMigration0027UpgradesWithExistingData", "/internal/store"},
	{"TestPGMigration0028HostKeyUpgrade", "/internal/store"},
	{"TestPGScanEnqueueIsAtomicWithThePublish", "/internal/store"},
	{"TestPGResetBlobScanOnAMissingRowIsNotAnError", "/internal/store"},
	{"TestPGVerdictDoesNotFollowAConcurrentOverwrite", "/internal/store"},
	{"TestPGAuditFailureRollsBackThePublishAndItsScan", "/internal/store"},
	{"TestPGApplicationRoleCanUseContentScans", "/internal/store"},
	{"TestPGJobDedupeCollapsesRepeatedEnqueues", "/internal/store"},
	{"TestLiveClamdDetectsEICAR", "/internal/av"},
	{"TestLiveClamdClassifiesTheDaemonsSizeLimit", "/internal/av"},
	{"TestLiveClamAVQuarantinesEICARAcrossTheWritePaths", "/internal/server"},
	{"TestLiveClamAVQuarantinesThroughWebDAV", "/internal/server"},
}

// mandatoryPrefixes are the name families that may never skip. A skip is an environment claim:
// either the dependency is missing (fail) or the test is optional (not in this list).
var mandatoryPrefixes = []string{"TestPG", "TestLiveClam"}

type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

func main() {
	path := flag.String("json", "", "path to the `go test -json` output (default stdin)")
	flag.Parse()

	var r io.Reader = os.Stdin
	if *path != "" {
		f, err := os.Open(*path)
		if err != nil {
			fail("open %s: %v", *path, err)
		}
		defer f.Close()
		r = f
	}
	problems, optionalSkips, err := evaluate(r)
	if err != nil {
		fail("%v", err)
	}
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, "mandatory integration evidence is incomplete:")
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "  "+p)
		}
		os.Exit(1)
	}
	fmt.Printf("evidence OK: %d required tests passed, no mandatory skips, %d optional skips\n",
		len(required), optionalSkips)
}

// evaluate is main's logic without the exit calls, so the parser is testable.
func evaluate(r io.Reader) (problems []string, optionalSkips int, err error) {
	passed := map[string]bool{}
	passedIn := map[string]string{}
	skipped := map[string]bool{}
	failed := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		var ev event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			// A go test -json stream can contain non-JSON build lines in old toolchains; a line
			// that is not a test event is not evidence either way.
			continue
		}
		switch ev.Action {
		case "pass":
			if ev.Test != "" {
				passed[ev.Test] = true
				passedIn[ev.Test] = ev.Package
			}
		case "fail":
			if ev.Test != "" {
				failed[ev.Test] = true
			}
		case "skip":
			if ev.Test != "" {
				skipped[ev.Test] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("read json stream: %w", err)
	}

	for _, req := range required {
		name := req.name
		if failed[name] {
			problems = append(problems, "FAILED: "+name)
			continue
		}
		if skipped[name] {
			problems = append(problems, "SKIPPED (mandatory): "+name)
			continue
		}
		if !passed[name] {
			problems = append(problems, "NOT EXECUTED: "+name)
			continue
		}
		if !strings.HasSuffix(passedIn[name], req.pkg) {
			problems = append(problems, "WRONG PACKAGE: "+name+" ran in "+passedIn[name]+
				", want a package ending in "+req.pkg)
		}
	}
	for name := range skipped {
		for _, p := range mandatoryPrefixes {
			if strings.HasPrefix(name, p) {
				problems = append(problems, "SKIPPED (mandatory family): "+name)
				break
			}
		}
	}
	sort.Strings(problems)
	return problems, len(skipped), nil
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
