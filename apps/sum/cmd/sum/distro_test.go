package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedNativeDistroDirectStartDoesNotRequireOptionalApp(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", "..", "..", ".."))
	agentsBody, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	agents := string(agentsBody)
	for _, want := range []string{
		"There is no Sum build, setup, initialization, or service.",
		"The optional Go application is separate from native startup.",
		"distribution of working instructions for agents using native HC in Herdr",
	} {
		if !strings.Contains(agents, want) {
			t.Fatalf("AGENTS.md missing native-startup independence statement %q", want)
		}
	}
	for _, name := range []string{"sum-work", "sum-review", "sum-finish", "sum-resume"} {
		path := filepath.Join(root, "skills", name, "SKILL.md")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("native distro skill missing: %v", err)
		}
		text := string(body)
		for _, forbidden := range []string{"sum host run", "sum host setup", "host.sock", "state.sqlite", "apps/sum", "Pi installation"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("native startup skill %s contains optional-app prerequisite %q", name, forbidden)
			}
		}
	}
	packageScript, err := os.ReadFile(filepath.Join(root, "apps", "sum", "scripts", "package-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(packageScript)), "cargo") {
		t.Fatal("release packaging script requires Cargo")
	}
	for _, absent := range []string{filepath.Join(root, "bin", "sumctl"), filepath.Join(root, "go", "cmd")} {
		if _, err = os.Lstat(absent); !os.IsNotExist(err) {
			t.Fatalf("native distro unexpectedly requires runtime executable path %s: %v", absent, err)
		}
	}
}
