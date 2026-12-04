package main

import (
	"strings"
	"testing"
)

// eventLine renders one go test -json event for a package-suffixed test name.
func eventLine(action, pkgSuffix, test string) string {
	return `{"Action":"` + action + `","Package":"github.com/EdisonJwa/newCloud` + pkgSuffix +
		`","Test":"` + test + `"}` + "\n"
}

// allRequired returns a JSON stream in which every required test passes in its package.
func allRequired() string {
	var b strings.Builder
	for _, req := range required {
		b.WriteString(eventLine("pass", req.pkg, req.name))
	}
	return b.String()
}

func TestEvaluateAcceptsACompleteRun(t *testing.T) {
	stream := allRequired() +
		eventLine("skip", "/internal/blob/s3", "TestS3NeedsCredentials") +
		"not json at all\n"
	problems, optional, err := evaluate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("complete run reported problems: %v", problems)
	}
	if optional != 1 {
		t.Fatalf("optional skips = %d, want 1", optional)
	}
}

func TestEvaluateRejectsAMissingMandatoryTest(t *testing.T) {
	var b strings.Builder
	for _, req := range required {
		if req.name == "TestLiveClamdDetectsEICAR" {
			continue
		}
		b.WriteString(eventLine("pass", req.pkg, req.name))
	}
	problems, _, err := evaluate(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "NOT EXECUTED: TestLiveClamdDetectsEICAR") {
		t.Fatalf("problems = %v, want the missing test named", problems)
	}
}

func TestEvaluateRejectsAMandatorySkipEvenWhenItAlsoPassed(t *testing.T) {
	stream := allRequired() +
		eventLine("skip", "/internal/store", "TestPGConformance/ContentScans/CountsReflectState")
	problems, _, err := evaluate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "SKIPPED (mandatory family)") {
		t.Fatalf("problems = %v, want the mandatory skip refused", problems)
	}
}

func TestEvaluateRejectsAMandatorySkipOutsideTheRequiredList(t *testing.T) {
	stream := allRequired() + eventLine("skip", "/internal/store", "TestPGCleanup")
	problems, _, err := evaluate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "TestPGCleanup") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a skipped TestPG* test was accepted: %v", problems)
	}
}

// TestEvaluateRejectsTheRightTestInTheWrongPackage: the same name in another selected package is
// not evidence that the required package ran it.
func TestEvaluateRejectsTheRightTestInTheWrongPackage(t *testing.T) {
	var b strings.Builder
	for _, req := range required {
		if req.name == "TestPGConformance" {
			continue
		}
		b.WriteString(eventLine("pass", req.pkg, req.name))
	}
	b.WriteString(eventLine("pass", "/internal/av", "TestPGConformance"))
	problems, _, err := evaluate(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "WRONG PACKAGE: TestPGConformance") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a same-named test in the wrong package was accepted: %v", problems)
	}
}
