package main

import (
	"strings"
	"testing"
)

// allRequired returns a JSON stream in which every required test passes.
func allRequired() string {
	var b strings.Builder
	for _, name := range required {
		b.WriteString(`{"Action":"pass","Test":"` + name + `"}` + "\n")
	}
	return b.String()
}

func TestEvaluateAcceptsACompleteRun(t *testing.T) {
	stream := allRequired() +
		`{"Action":"skip","Test":"TestS3NeedsCredentials"}` + "\n" +
		`not json at all` + "\n"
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
	stream := allRequired()
	// Remove one required PASS by rebuilding the stream without it.
	var b strings.Builder
	for _, name := range required {
		if name == "TestLiveClamdDetectsEICAR" {
			continue
		}
		b.WriteString(`{"Action":"pass","Test":"` + name + `"}` + "\n")
	}
	_ = stream
	problems, _, err := evaluate(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "NOT EXECUTED: TestLiveClamdDetectsEICAR") {
		t.Fatalf("problems = %v, want the missing test named", problems)
	}
}

func TestEvaluateRejectsAMandatorySkipEvenWhenItAlsoPassed(t *testing.T) {
	stream := allRequired() + `{"Action":"skip","Test":"TestPGConformance/ContentScans/CountsReflectState"}` + "\n"
	problems, _, err := evaluate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "SKIPPED (mandatory family)") {
		t.Fatalf("problems = %v, want the mandatory skip refused", problems)
	}
}

func TestEvaluateRejectsAMandatorySkipOutsideTheRequiredList(t *testing.T) {
	stream := allRequired() + `{"Action":"skip","Test":"TestPGCleanup"}` + "\n"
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
