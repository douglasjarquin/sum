package run

import (
	"os"
	"path/filepath"
	"testing"
)

func passingExecution() *execution {
	code := 0
	return &execution{Exit: &code}
}

func conditionalScenario(command string) scenario {
	return scenario{
		ID:                 "feature.case",
		Driver:             "automated",
		DriverText:         "automated when " + command + " is available",
		ConditionalCommand: command,
	}
}

func TestConditionalLaneCreditUsesOnlyTaskRecordedExecution(t *testing.T) {
	bin := t.TempDir()
	command := filepath.Join(bin, "conditional-good")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	s := &session{}
	rows := s.scenarioResults([]scenario{conditionalScenario("conditional-good")}, passingExecution(), map[string]string{"conditional-good": "skipped"})
	if rows[0].Status != "not-run" {
		t.Fatalf("outer command exists but inner task skipped: row = %v, want not-run", rows[0])
	}

	t.Setenv("PATH", filepath.Join(bin, "missing"))
	rows = s.scenarioResults([]scenario{conditionalScenario("conditional-good")}, passingExecution(), map[string]string{"conditional-good": "executed"})
	if rows[0].Status != "pass" {
		t.Fatalf("outer command missing but inner task executed: row = %v, want pass", rows[0])
	}
}

func TestConditionalDriverAcceptsCombinedCargoHCLane(t *testing.T) {
	match := conditionalDriver.FindStringSubmatch("automated when cargo+hc is available: `example_test.go`")
	if len(match) != 2 || match[1] != "cargo+hc" {
		t.Fatalf("combined conditional driver parse: %v", match)
	}
}

func TestConditionalLaneObservationsFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lanes.txt")
	if got := readConditionalLaneObservations(path); len(got) != 0 {
		t.Fatalf("missing lane file produced observations: %v", got)
	}
	if err := os.WriteFile(path, []byte("cargo=executed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readConditionalLaneObservations(path); got["cargo"] != "executed" {
		t.Fatalf("executed lane observation = %v", got)
	}

	s := &session{}
	for name, lanes := range map[string]map[string]string{
		"skipped":   {"cargo": "skipped"},
		"invalid":   {"cargo": "invalid"},
		"omitted":   {},
		"duplicate": nil,
	} {
		if name == "duplicate" {
			if err := os.WriteFile(path, []byte("cargo=skipped\ncargo=executed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			lanes = readConditionalLaneObservations(path)
		}
		rows := s.scenarioResults([]scenario{conditionalScenario("cargo")}, passingExecution(), lanes)
		if rows[0].Status != "not-run" {
			t.Fatalf("%s observation was credited: %v", name, rows[0])
		}
	}
}

func TestConditionalLaneMalformedObservationsPoisonLane(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lanes.txt")
	s := &session{}
	for name, contents := range map[string]string{
		"valid then malformed":   "cargo=executed\ncargo=garbled\n",
		"malformed then valid":   "cargo=garbled\ncargo=executed\n",
		"unrelated lane remains": "cargo=garbled\ncargo=executed\nother=executed\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
			lanes := readConditionalLaneObservations(path)
			if lanes["cargo"] != "invalid" {
				t.Fatalf("malformed duplicate cargo lane = %q, want invalid in %v", lanes["cargo"], lanes)
			}
			rows := s.scenarioResults([]scenario{conditionalScenario("cargo"), conditionalScenario("other")}, passingExecution(), lanes)
			if rows[0].Status != "not-run" {
				t.Fatalf("malformed duplicate cargo lane was credited: %v", rows[0])
			}
			if name == "unrelated lane remains" && rows[1].Status != "pass" {
				t.Fatalf("valid unrelated lane was not credited: %v", rows[1])
			}
		})
	}
}
