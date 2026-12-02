package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConditionalCommandAvailableRequiresExecutableSuccess(t *testing.T) {
	bin := t.TempDir()
	good := filepath.Join(bin, "conditional-good")
	bad := filepath.Join(bin, "conditional-bad")
	if err := os.WriteFile(good, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("#!/bin/sh\nexit 127\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if !conditionalCommandAvailable("conditional-good") {
		t.Fatal("successful conditional command was considered unavailable")
	}
	for _, command := range []string{"conditional-bad", "conditional-missing"} {
		if conditionalCommandAvailable(command) {
			t.Fatalf("%s was considered available", command)
		}
	}
}

func TestConditionalAutomatedScenarioIsNotCreditedWhenCommandUnavailable(t *testing.T) {
	bin := t.TempDir()
	good := filepath.Join(bin, "conditional-good")
	if err := os.WriteFile(good, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	code := 0
	execution := &execution{Exit: &code}
	base := scenario{ID: "feature.case", Driver: "automated", DriverText: "automated when conditional-good is available", ConditionalCommand: strings.ToLower("conditional-good")}
	s := &session{}
	rows := s.scenarioResults([]scenario{base}, execution)
	if rows[0].Status != "pass" {
		t.Fatalf("available conditional row = %v, want pass", rows[0])
	}
	base.ID, base.ConditionalCommand = "feature.missing", "conditional-missing"
	rows = s.scenarioResults([]scenario{base}, execution)
	if rows[0].Status != "not-run" {
		t.Fatalf("unavailable conditional row = %v, want not-run", rows[0])
	}
}
